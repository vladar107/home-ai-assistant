package integration

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

// Credentials is the file store for integration tokens: one
// <root>/<principal>/<integration>.json per connection, mode 0600 inside 0700 directories. A file
// placed there by the operator is adopted the same way as one written by the application.
//
// A record is either a key, a static token the user or operator supplied, or an OAuth grant. Each
// reads only as its own kind: a record of the other kind reads as not found, so a secret of one
// kind is never sent as the other.
type Credentials struct {
	root string
}

const (
	credentialKindKey   = "key"
	credentialKindGrant = "grant"
)

// A record without a kind is a key, the only record there was before grants.
type credentialFile struct {
	Kind            string `json:"kind,omitempty"`
	Token           string `json:"token,omitempty"`
	RefreshToken    string `json:"refresh_token,omitempty"`
	AccessToken     string `json:"access_token,omitempty"`
	AccessExpiresAt string `json:"access_expires_at,omitempty"`
}

// Grant is the secret part of an OAuth grant. RefreshToken is empty when the authorization server
// issued none, and AccessExpiry is zero when it named no lifetime.
type Grant struct {
	RefreshToken string
	AccessToken  string
	AccessExpiry time.Time
}

func NewCredentials(root string) (*Credentials, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("integration credentials directory is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve integration credentials directory: %w", err)
	}
	if err := preparePrivateDirectory(absolute); err != nil {
		return nil, err
	}
	return &Credentials{root: absolute}, nil
}

// Read returns the key for the principal's integration. A missing file, or a grant record, reads
// as not connected; a file that is not a credential record is an error so an unsafe operator
// placement is reported rather than silently used.
func (c *Credentials) Read(principalID, integration string) (string, bool, error) {
	record, found, err := c.read(principalID, integration)
	if err != nil || !found || record.Kind != credentialKindKey {
		return "", false, err
	}
	return record.Token, true, nil
}

// Write stores token as the principal's key for the integration, replacing any earlier record.
func (c *Credentials) Write(principalID, integration, token string) error {
	return c.write(principalID, integration, credentialFile{Kind: credentialKindKey, Token: token})
}

// ReadGrant returns the OAuth grant for the principal's integration. A missing file, or a key
// record, reads as not found.
func (c *Credentials) ReadGrant(principalID, integration string) (Grant, bool, error) {
	record, found, err := c.read(principalID, integration)
	if err != nil || !found || record.Kind != credentialKindGrant {
		return Grant{}, false, err
	}
	grant := Grant{RefreshToken: record.RefreshToken, AccessToken: record.AccessToken}
	if record.AccessExpiresAt != "" {
		if grant.AccessExpiry, err = time.Parse(time.RFC3339Nano, record.AccessExpiresAt); err != nil {
			return Grant{}, false, fmt.Errorf("%s credentials file is not a credential record", integration)
		}
	}
	return grant, true, nil
}

// WriteGrant stores grant as the principal's OAuth grant for the integration, replacing any
// earlier record.
func (c *Credentials) WriteGrant(principalID, integration string, grant Grant) error {
	if strings.TrimSpace(grant.AccessToken) == "" {
		return fmt.Errorf("%s grant has no access token", integration)
	}
	record := credentialFile{Kind: credentialKindGrant, RefreshToken: grant.RefreshToken, AccessToken: grant.AccessToken}
	if !grant.AccessExpiry.IsZero() {
		record.AccessExpiresAt = grant.AccessExpiry.UTC().Format(time.RFC3339Nano)
	}
	return c.write(principalID, integration, record)
}

func (c *Credentials) read(principalID, integration string) (credentialFile, bool, error) {
	path, err := c.path(principalID, integration)
	if err != nil {
		return credentialFile{}, false, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return credentialFile{}, false, nil
	}
	if err != nil {
		return credentialFile{}, false, fmt.Errorf("inspect %s credentials: %w", integration, err)
	}
	if !info.Mode().IsRegular() {
		return credentialFile{}, false, fmt.Errorf("%s credentials file must be a regular file", integration)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return credentialFile{}, false, fmt.Errorf("read %s credentials: %w", integration, err)
	}
	var record credentialFile
	if err := json.Unmarshal(contents, &record); err != nil || !record.valid() {
		return credentialFile{}, false, fmt.Errorf("%s credentials file is not a credential record", integration)
	}
	if record.Kind == "" {
		record.Kind = credentialKindKey
	}
	return record, true, nil
}

func (r credentialFile) valid() bool {
	switch r.Kind {
	case "", credentialKindKey:
		return strings.TrimSpace(r.Token) != ""
	case credentialKindGrant:
		return strings.TrimSpace(r.AccessToken) != ""
	default:
		return false
	}
}

func (c *Credentials) write(principalID, integration string, record credentialFile) error {
	path, err := c.path(principalID, integration)
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	if err := preparePrivateDirectory(directory); err != nil {
		return err
	}
	contents, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode %s credentials: %w", integration, err)
	}
	// The temporary file shares the directory so the rename cannot cross a filesystem.
	file, err := os.CreateTemp(directory, integration+".*")
	if err != nil {
		return fmt.Errorf("create %s credentials file: %w", integration, err)
	}
	temporaryPath := file.Name()
	if err := writeCredentialFile(file, contents); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("write %s credentials: %w", integration, err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("install %s credentials file: %w", integration, err)
	}
	return nil
}

func (c *Credentials) Remove(principalID, integration string) (bool, error) {
	path, err := c.path(principalID, integration)
	if err != nil {
		return false, err
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("remove %s credentials: %w", integration, err)
	}
	return true, nil
}

func (c *Credentials) path(principalID, integration string) (string, error) {
	name, err := agentruntime.ProfileDirectoryName(principalID)
	if err != nil {
		return "", err
	}
	if !integrationNamePattern.MatchString(integration) {
		return "", fmt.Errorf("integration name cannot name a credentials file")
	}
	return filepath.Join(c.root, name, integration+".json"), nil
}

func writeCredentialFile(file *os.File, contents []byte) error {
	defer file.Close()
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	if _, err := file.Write(contents); err != nil {
		return err
	}
	return file.Sync()
}

func preparePrivateDirectory(path string) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("integration credentials directory %q must be a real directory", path)
		}
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(path, 0o700); err != nil {
			return fmt.Errorf("create integration credentials directory: %w", err)
		}
		if err := os.Chmod(path, 0o700); err != nil {
			return fmt.Errorf("secure integration credentials directory: %w", err)
		}
	case err != nil:
		return fmt.Errorf("inspect integration credentials directory: %w", err)
	}
	return nil
}
