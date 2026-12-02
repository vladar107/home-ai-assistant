package config

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/http/httpguts"
)

const (
	maxMCPServers               = 12
	maxMCPToolsPerServer        = 16
	maxMCPTitleLength           = 48
	maxMCPDescriptionLength     = 160
	maxMCPGuidanceLength        = 300
	maxMCPToolNameLength        = 128
	maxMCPToolDescriptionLength = 1024
	maxMCPKeyPrefixLength       = 32
	maxMCPKeyPatternLength      = 256
	maxMCPArgumentNameLength    = 128
	maxMCPConstants             = 16
	maxMCPConstantsBytes        = 4 << 10
	// maxMCPOriginLength matches the integration_connections workspace column the origin of a
	// keyed server is recorded in.
	maxMCPOriginLength = 128

	defaultMCPKeyHeader = "Authorization"
	defaultMCPKeyPrefix = "Bearer "

	maxMCPOAuthScopes      = 32
	maxMCPOAuthScopeLength = 128
	maxMCPClientIDLength   = 256
	maxMCPCAFileSize       = 64 << 10
	// maxMCPOAuthURLLength matches the mcp_oauth_grants and mcp_oauth_clients columns the
	// issuer, resource, client ID, and redirect are recorded in.
	maxMCPOAuthURLLength      = 2048
	maxMCPOAuthSecretFileSize = 4 << 10
)

var mcpServerNamePattern = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

// mcpReservedHeaders are the headers a key must never be sent in: hop-by-hop headers a proxy
// strips or acts on, and Host. Content-* headers are refused by prefix.
var mcpReservedHeaders = map[string]struct{}{
	"connection":          {},
	"keep-alive":          {},
	"proxy-authenticate":  {},
	"proxy-authorization": {},
	"te":                  {},
	"trailer":             {},
	"transfer-encoding":   {},
	"upgrade":             {},
	"host":                {},
	// The client sets these itself on every request.
	"accept":               {},
	"mcp-session-id":       {},
	"mcp-protocol-version": {},
}

type MCPAuth string

const (
	MCPAuthNone  MCPAuth = "none"
	MCPAuthKey   MCPAuth = "key"
	MCPAuthOAuth MCPAuth = "oauth"
)

// MCPOAuthClientKind says how the application identifies itself to an OAuth server's issuer.
type MCPOAuthClientKind string

const (
	MCPOAuthClientMetadataDocument MCPOAuthClientKind = "metadata_document"
	MCPOAuthClientRegistered       MCPOAuthClientKind = "registered"
	MCPOAuthClientDynamic          MCPOAuthClientKind = "dynamic"
)

// MCPOAuth is the OAuth part of an `oauth` catalog entry. Resource is empty when the entry names
// none. ClientID and ClientSecretFile apply only to a registered client; ClientSecretFile is empty
// for a public one. CAFile applies only with PrivateNetwork.
type MCPOAuth struct {
	Issuer           string
	Scopes           []string
	Resource         string
	Client           MCPOAuthClientKind
	ClientID         string
	ClientSecretFile string
	PrivateNetwork   bool
	CAFile           string
}

// MCPConfig is the operator's catalog of MCP servers. An empty catalog means the feature is off.
type MCPConfig struct {
	ServersFile string
	Servers     []MCPServer
	// OAuthClientID is the URL of the client metadata document the application publishes;
	// OAuthRedirectURL is the loopback address the browser is sent back to after consent.
	OAuthClientID    string
	OAuthRedirectURL string
}

func (c MCPConfig) usesOAuth() (oauth, metadataDocument bool) {
	for _, server := range c.Servers {
		if server.OAuth == nil {
			continue
		}
		oauth = true
		if server.OAuth.Client == MCPOAuthClientMetadataDocument {
			metadataDocument = true
		}
	}
	return oauth, metadataDocument
}

func (c MCPConfig) validate(googleRedirectURL string) error {
	oauth, metadataDocument := c.usesOAuth()
	if metadataDocument {
		if err := validateMCPClientIDURL(c.OAuthClientID); err != nil {
			return err
		}
	}
	if !oauth {
		return nil
	}
	return validateMCPRedirectURL(c.OAuthRedirectURL, googleRedirectURL)
}

func validateMCPClientIDURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" ||
		strings.Contains(raw, "#") || parsed.Path == "" || parsed.Path == "/" || hasDotSegment(parsed.Path) {
		return fmt.Errorf("HOME_AGENT_MCP_OAUTH_CLIENT_ID: must be an https URL with a path, required by a metadata_document entry")
	}
	if utf8.RuneCountInString(raw) > maxMCPOAuthURLLength {
		return fmt.Errorf("HOME_AGENT_MCP_OAUTH_CLIENT_ID: is longer than %d characters", maxMCPOAuthURLLength)
	}
	return nil
}

func hasDotSegment(urlPath string) bool {
	for _, segment := range strings.Split(urlPath, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

func validateMCPRedirectURL(raw, googleRedirectURL string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "http" || !isLoopbackHost(parsed.Hostname()) || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(raw, "#") ||
		parsed.Port() == "" || parsed.Path == "" || parsed.Path == "/" {
		return fmt.Errorf("HOME_AGENT_MCP_OAUTH_REDIRECT_URL: must be a plain http loopback address with a port and a path, required by an oauth entry")
	}
	if utf8.RuneCountInString(raw) > maxMCPOAuthURLLength {
		return fmt.Errorf("HOME_AGENT_MCP_OAUTH_REDIRECT_URL: is longer than %d characters", maxMCPOAuthURLLength)
	}
	other, err := url.Parse(googleRedirectURL)
	if err != nil {
		return nil
	}
	if sameOrigin(parsed, other) && (strings.HasPrefix(other.Path, parsed.Path) || strings.HasPrefix(parsed.Path, other.Path)) {
		return fmt.Errorf("HOME_AGENT_MCP_OAUTH_REDIRECT_URL: must differ from HOME_AGENT_GOOGLE_REDIRECT_URL and neither may be a prefix of the other")
	}
	return nil
}

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && EffectivePort(a) == EffectivePort(b)
}

// EffectivePort is the URL's port, or its scheme's default when it names none.
func EffectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (c MCPConfig) Enabled() bool {
	return len(c.Servers) > 0
}

// MCPServer is one catalog entry. KeyHeader, KeyPrefix, and KeyPattern apply only to a key
// server and OAuth only to an oauth server; KeyPattern is nil when the entry names none.
// Principals is nil when everyone may use the server.
type MCPServer struct {
	Name        string
	Title       string
	Description string
	URL         string
	Auth        MCPAuth
	KeyHeader   string
	KeyPrefix   string
	KeyPattern  *regexp.Regexp
	OAuth       *MCPOAuth
	Tools       []MCPTool
	Guidance    string
	Principals  []string
	// Suggestions is nil unless the entry maps the assistant's task suggestions onto a write tool.
	Suggestions *MCPSuggestions
}

// MCPSuggestionProjectTool ends the name of the tool that stores a principal's target project for
// suggestions, offered as mcp_<server>_set_suggestion_project.
const MCPSuggestionProjectTool = "set_suggestion_project"

// MCPSuggestions maps a suggestion onto one of the server's write tools: Tool is its remote name,
// Title, Details, and Project the arguments that take the suggestion's title, its details, and the
// principal's target project, and Constants the values of the other arguments the tool requires.
type MCPSuggestions struct {
	Tool      string
	Title     string
	Details   string
	Project   string
	Constants map[string]json.RawMessage
}

// MCPTool is one allowlisted remote tool. Description is empty unless the entry pins one. Write
// marks a tool whose every call waits for the user's confirmation.
type MCPTool struct {
	Name        string
	Description string
	Write       bool
}

// Origin returns scheme://host[:port] of the server's URL, with the host in lower case.
func (s MCPServer) Origin() string {
	parsed, err := url.Parse(s.URL)
	if err != nil {
		return ""
	}
	return parsed.Scheme + "://" + strings.ToLower(parsed.Host)
}

// Allows reports whether the principal may use the server.
func (s MCPServer) Allows(principalID string) bool {
	if s.Principals == nil {
		return true
	}
	for _, principal := range s.Principals {
		if principal == principalID {
			return true
		}
	}
	return false
}

type mcpServersFile struct {
	Servers []mcpServerEntry `json:"servers"`
}

// mcpServerEntry keeps the header and prefix as pointers so an explicit empty prefix (a bare key)
// is told apart from an absent one, which takes the default.
type mcpServerEntry struct {
	Name        string               `json:"name"`
	Title       string               `json:"title"`
	Description string               `json:"description"`
	URL         string               `json:"url"`
	Auth        MCPAuth              `json:"auth"`
	KeyHeader   *string              `json:"key_header"`
	KeyPrefix   *string              `json:"key_prefix"`
	KeyPattern  *string              `json:"key_pattern"`
	OAuth       *mcpOAuthEntry       `json:"oauth"`
	Tools       []mcpToolEntry       `json:"tools"`
	Guidance    string               `json:"guidance"`
	Principals  []string             `json:"principals"`
	Suggestions *mcpSuggestionsEntry `json:"suggestions"`
}

type mcpSuggestionsEntry struct {
	Tool      string                     `json:"tool"`
	Title     string                     `json:"title"`
	Details   string                     `json:"details"`
	Project   string                     `json:"project"`
	Constants map[string]json.RawMessage `json:"constants"`
}

type mcpOAuthEntry struct {
	Issuer           string             `json:"issuer"`
	Scopes           *[]string          `json:"scopes"`
	Resource         string             `json:"resource"`
	Client           MCPOAuthClientKind `json:"client"`
	ClientID         string             `json:"client_id"`
	ClientSecretFile string             `json:"client_secret_file"`
	PrivateNetwork   bool               `json:"private_network"`
	CAFile           string             `json:"ca_file"`
}

type mcpToolEntry struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Write       bool   `json:"write"`
}

func loadMCPConfig(cfg *MCPConfig) error {
	cfg.ServersFile = strings.TrimSpace(os.Getenv("HOME_AGENT_MCP_SERVERS_FILE"))
	if cfg.ServersFile == "" {
		return nil
	}
	servers, err := loadMCPServers(cfg.ServersFile)
	if err != nil {
		return err
	}
	cfg.Servers = servers
	cfg.OAuthClientID = strings.TrimSpace(os.Getenv("HOME_AGENT_MCP_OAUTH_CLIENT_ID"))
	cfg.OAuthRedirectURL = strings.TrimSpace(os.Getenv("HOME_AGENT_MCP_OAUTH_REDIRECT_URL"))
	return nil
}

func loadMCPServers(path string) ([]MCPServer, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: cannot open configured file")
	}
	defer file.Close()

	var document mcpServersFile
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: invalid JSON")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: invalid trailing content")
	}
	if len(document.Servers) == 0 {
		return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: must list at least one server")
	}
	if len(document.Servers) > maxMCPServers {
		return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: lists more than %d servers", maxMCPServers)
	}
	servers := make([]MCPServer, 0, len(document.Servers))
	names := make(map[string]struct{}, len(document.Servers))
	for _, entry := range document.Servers {
		server, err := entry.server()
		if err != nil {
			return nil, err
		}
		if _, duplicate := names[server.Name]; duplicate {
			return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q appears twice", server.Name)
		}
		names[server.Name] = struct{}{}
		servers = append(servers, server)
	}
	return servers, nil
}

func (e mcpServerEntry) server() (MCPServer, error) {
	if !mcpServerNamePattern.MatchString(e.Name) {
		return MCPServer{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q is not a server name", e.Name)
	}
	server := MCPServer{
		Name:        e.Name,
		Title:       strings.TrimSpace(e.Title),
		Description: strings.TrimSpace(e.Description),
		URL:         strings.TrimSpace(e.URL),
		Auth:        e.Auth,
		Guidance:    strings.TrimSpace(e.Guidance),
	}
	if err := validateMCPLine(server.Name, "title", server.Title, maxMCPTitleLength, true); err != nil {
		return MCPServer{}, err
	}
	if err := validateMCPLine(server.Name, "description", server.Description, maxMCPDescriptionLength, true); err != nil {
		return MCPServer{}, err
	}
	if err := validateMCPLine(server.Name, "guidance", server.Guidance, maxMCPGuidanceLength, false); err != nil {
		return MCPServer{}, err
	}
	carriesKeys, err := validateMCPURL(server.Name, server.URL)
	if err != nil {
		return MCPServer{}, err
	}
	if err := e.applyAuth(&server, carriesKeys); err != nil {
		return MCPServer{}, err
	}
	tools, err := e.tools()
	if err != nil {
		return MCPServer{}, err
	}
	server.Tools = tools
	if e.Suggestions != nil {
		suggestions, err := e.Suggestions.validate(e.Name, tools)
		if err != nil {
			return MCPServer{}, err
		}
		server.Suggestions = &suggestions
	}
	principals, err := e.principals()
	if err != nil {
		return MCPServer{}, err
	}
	server.Principals = principals
	return server, nil
}

func validateMCPLine(server, field, value string, maxLength int, required bool) error {
	if value == "" {
		if required {
			return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q needs a %s", server, field)
		}
		return nil
	}
	if utf8.RuneCountInString(value) > maxLength {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q %s is longer than %d characters", server, field, maxLength)
	}
	if !singleLine(value) {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q %s must be a single line", server, field)
	}
	return nil
}

func singleLine(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

// validateMCPURL reports whether the URL may carry a user's key: over HTTPS, or to a loopback host.
// It never echoes the URL, since a mistyped one may hold credentials.
func validateMCPURL(server, raw string) (carriesKeys bool, err error) {
	return validateMCPURLField(server, "url", raw)
}

func validateMCPURLField(server, field, raw string) (carriesKeys bool, err error) {
	parsed, parseErr := url.Parse(raw)
	if parseErr != nil || !parsed.IsAbs() || parsed.Opaque != "" {
		return false, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q %s must be an absolute http or https URL", server, field)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q %s must be an absolute http or https URL", server, field)
	}
	if parsed.Hostname() == "" {
		return false, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q %s has no host", server, field)
	}
	if parsed.User != nil {
		return false, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q %s must not carry user info", server, field)
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(raw, "?") {
		return false, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q %s must not carry a query", server, field)
	}
	if parsed.Fragment != "" || strings.Contains(raw, "#") {
		return false, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q %s must not carry a fragment", server, field)
	}
	if len(parsed.Scheme+"://"+parsed.Host) > maxMCPOriginLength {
		return false, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q %s origin is longer than %d characters", server, field, maxMCPOriginLength)
	}
	host := parsed.Hostname()
	ip := net.ParseIP(host)
	loopback := strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
	return parsed.Scheme == "https" || loopback, nil
}

func (e mcpServerEntry) applyAuth(server *MCPServer, carriesKeys bool) error {
	switch e.Auth {
	case MCPAuthNone:
		if e.OAuth != nil {
			return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q sets oauth without auth oauth", server.Name)
		}
		if e.KeyHeader != nil || e.KeyPrefix != nil || e.KeyPattern != nil {
			return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q sets key_header, key_prefix, or key_pattern without auth key", server.Name)
		}
		return nil
	case MCPAuthOAuth:
		return e.applyOAuth(server)
	case MCPAuthKey:
	default:
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q auth must be none, key, or oauth", server.Name)
	}
	if e.OAuth != nil {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q sets oauth without auth oauth", server.Name)
	}
	if !carriesKeys {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q uses auth key and must use https unless its host is loopback", server.Name)
	}
	server.KeyHeader = defaultMCPKeyHeader
	if e.KeyHeader != nil {
		server.KeyHeader = *e.KeyHeader
	}
	if err := validateMCPKeyHeader(server.Name, server.KeyHeader); err != nil {
		return err
	}
	server.KeyPrefix = defaultMCPKeyPrefix
	if e.KeyPrefix != nil {
		server.KeyPrefix = *e.KeyPrefix
	}
	if utf8.RuneCountInString(server.KeyPrefix) > maxMCPKeyPrefixLength || !httpguts.ValidHeaderFieldValue(server.KeyPrefix) {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q key_prefix must be at most %d characters with no line breaks or control characters", server.Name, maxMCPKeyPrefixLength)
	}
	if e.KeyPattern != nil {
		if *e.KeyPattern == "" || len(*e.KeyPattern) > maxMCPKeyPatternLength {
			return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q key_pattern must be 1 to %d characters", server.Name, maxMCPKeyPatternLength)
		}
		// Anchored so the pattern describes the whole key, not some part of the message.
		pattern, err := regexp.Compile(`^(?:` + *e.KeyPattern + `)$`)
		if err != nil {
			return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q key_pattern does not compile", server.Name)
		}
		server.KeyPattern = pattern
	}
	return nil
}

// applyOAuth requires https for the entry's url, issuer and resource, loopback included: the oauth
// client reaches every one of them over https alone.
func (e mcpServerEntry) applyOAuth(server *MCPServer) error {
	if e.KeyHeader != nil || e.KeyPrefix != nil || e.KeyPattern != nil {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q sets key_header, key_prefix, or key_pattern with auth oauth", server.Name)
	}
	if !isHTTPS(server.URL) {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q uses auth oauth and must use https", server.Name)
	}
	if e.OAuth == nil {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q uses auth oauth and needs an oauth object", server.Name)
	}
	oauth, err := e.OAuth.validate(server.Name, server.URL)
	if err != nil {
		return err
	}
	server.OAuth = &oauth
	return nil
}

func (o mcpOAuthEntry) validate(server, serverURL string) (MCPOAuth, error) {
	issuer := strings.TrimSpace(o.Issuer)
	if issuer == "" {
		return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth needs an issuer", server)
	}
	if _, err := validateMCPURLField(server, "oauth issuer", issuer); err != nil {
		return MCPOAuth{}, err
	}
	if !isHTTPS(issuer) {
		return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth issuer must use https", server)
	}
	if utf8.RuneCountInString(issuer) > maxMCPOAuthURLLength {
		return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth issuer is longer than %d characters", server, maxMCPOAuthURLLength)
	}
	oauth := MCPOAuth{Issuer: issuer, Client: o.Client, PrivateNetwork: o.PrivateNetwork}
	if oauth.Client == "" {
		oauth.Client = MCPOAuthClientMetadataDocument
	}
	switch oauth.Client {
	case MCPOAuthClientMetadataDocument, MCPOAuthClientRegistered, MCPOAuthClientDynamic:
	default:
		return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth client must be metadata_document, registered, or dynamic", server)
	}
	if o.Scopes == nil {
		return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth needs scopes, which may be empty", server)
	}
	if len(*o.Scopes) > maxMCPOAuthScopes {
		return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth lists more than %d scopes", server, maxMCPOAuthScopes)
	}
	oauth.Scopes = make([]string, 0, len(*o.Scopes))
	for _, scope := range *o.Scopes {
		if scope == "" || len(scope) > maxMCPOAuthScopeLength || !validScopeToken(scope) {
			return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth has a scope that is empty, longer than %d characters, or not a valid scope token", server, maxMCPOAuthScopeLength)
		}
		oauth.Scopes = append(oauth.Scopes, scope)
	}
	if resource := strings.TrimSpace(o.Resource); resource != "" {
		if _, err := validateMCPURLField(server, "oauth resource", resource); err != nil {
			return MCPOAuth{}, err
		}
		if !isHTTPS(resource) {
			return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth resource must use https", server)
		}
		// An explicit resource does not follow the url, so a url moved to another origin would
		// otherwise keep matching the grants made for the old one.
		parsedResource, _ := url.Parse(resource)
		parsedURL, _ := url.Parse(serverURL)
		if !sameOrigin(parsedResource, parsedURL) {
			return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth resource must have the url's scheme, host, and port", server)
		}
		oauth.Resource = resource
	}
	resource := oauth.Resource
	if resource == "" {
		resource = serverURL
	}
	if utf8.RuneCountInString(resource) > maxMCPOAuthURLLength {
		return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth resource, or the url it defaults to, is longer than %d characters", server, maxMCPOAuthURLLength)
	}
	if err := o.applyClient(&oauth, server); err != nil {
		return MCPOAuth{}, err
	}
	if o.CAFile != "" {
		if !o.PrivateNetwork {
			return MCPOAuth{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth sets ca_file without private_network", server)
		}
		if err := validateMCPCAFile(server, o.CAFile); err != nil {
			return MCPOAuth{}, err
		}
		oauth.CAFile = o.CAFile
	}
	return oauth, nil
}

func isHTTPS(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https"
}

// validScopeToken reports whether the scope is an RFC 6749 section 3.3 scope-token.
func validScopeToken(scope string) bool {
	for i := 0; i < len(scope); i++ {
		c := scope[i]
		if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func hasSpaceOrControl(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0
}

func (o mcpOAuthEntry) applyClient(oauth *MCPOAuth, server string) error {
	if oauth.Client != MCPOAuthClientRegistered {
		if o.ClientID != "" || o.ClientSecretFile != "" {
			return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth sets client_id or client_secret_file without client registered", server)
		}
		return nil
	}
	clientID := strings.TrimSpace(o.ClientID)
	if clientID == "" || utf8.RuneCountInString(clientID) > maxMCPClientIDLength || hasSpaceOrControl(clientID) {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth with client registered needs a client_id of at most %d characters without whitespace", server, maxMCPClientIDLength)
	}
	oauth.ClientID = clientID
	if o.ClientSecretFile != "" {
		if err := validateMCPSecretFile(server, o.ClientSecretFile); err != nil {
			return err
		}
		oauth.ClientSecretFile = o.ClientSecretFile
	}
	return nil
}

func validateMCPSecretFile(server, file string) error {
	switch _, err := ReadMCPOAuthSecretFile(file); {
	case errors.Is(err, errMCPSecretFileUnusable):
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth client_secret_file must be a small regular file", server)
	case err != nil:
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth client_secret_file does not contain a secret", server)
	}
	return nil
}

var (
	errMCPSecretFileUnusable = errors.New("the client secret file is missing, not a regular file, or larger than 4 KiB")
	errMCPSecretFileEmpty    = errors.New("the client secret file holds no secret without whitespace")
)

// ReadMCPOAuthSecretFile reads an oauth entry's client_secret_file: a regular file of at most
// 4 KiB holding one secret without whitespace, trimmed. Its errors never carry the contents.
func ReadMCPOAuthSecretFile(file string) (string, error) {
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxMCPOAuthSecretFileSize {
		return "", errMCPSecretFileUnusable
	}
	contents, err := os.ReadFile(file)
	if err != nil {
		return "", errMCPSecretFileUnusable
	}
	secret := strings.TrimSpace(string(contents))
	if secret == "" || !utf8.ValidString(secret) || strings.ContainsAny(secret, " \t\r\n") {
		return "", errMCPSecretFileEmpty
	}
	return secret, nil
}

func validateMCPCAFile(server, file string) error {
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxMCPCAFileSize {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth ca_file must be a small regular file", server)
	}
	contents, err := os.ReadFile(file)
	if err != nil || !hasPEMCertificate(contents) {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q oauth ca_file must hold at least one PEM certificate", server)
	}
	return nil
}

func hasPEMCertificate(data []byte) bool {
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			return false
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err == nil {
			return true
		}
	}
}

func validateMCPKeyHeader(server, header string) error {
	if !httpguts.ValidHeaderFieldName(header) {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q key_header is not a valid header name", server)
	}
	lower := strings.ToLower(header)
	if _, reserved := mcpReservedHeaders[lower]; reserved || strings.HasPrefix(lower, "content-") {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q key_header must not be a hop-by-hop, Host, Content-*, or MCP transport header", server)
	}
	return nil
}

func (e mcpServerEntry) tools() ([]MCPTool, error) {
	if len(e.Tools) == 0 {
		return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q allowlists no tools", e.Name)
	}
	if len(e.Tools) > maxMCPToolsPerServer {
		return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q allowlists more than %d tools", e.Name, maxMCPToolsPerServer)
	}
	tools := make([]MCPTool, 0, len(e.Tools))
	names := make(map[string]struct{}, len(e.Tools))
	for _, entry := range e.Tools {
		if entry.Name == "" || utf8.RuneCountInString(entry.Name) > maxMCPToolNameLength || strings.IndexFunc(entry.Name, unicode.IsSpace) >= 0 || !singleLine(entry.Name) {
			return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q has a tool name that is empty, longer than %d characters, or contains whitespace", e.Name, maxMCPToolNameLength)
		}
		if _, duplicate := names[entry.Name]; duplicate {
			return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q allowlists %q twice", e.Name, entry.Name)
		}
		names[entry.Name] = struct{}{}
		tool := MCPTool{Name: entry.Name, Description: strings.TrimSpace(entry.Description), Write: entry.Write}
		if tool.Write && destructiveMCPTool(entry.Name) {
			return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q tool %q deletes or removes, so it cannot be a write tool", e.Name, entry.Name)
		}
		if entry.Description != "" && tool.Description == "" {
			return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q tool %q has a blank description", e.Name, entry.Name)
		}
		if utf8.RuneCountInString(tool.Description) > maxMCPToolDescriptionLength {
			return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q tool %q description is longer than %d characters", e.Name, entry.Name, maxMCPToolDescriptionLength)
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

// destructiveMCPTool reports whether a remote tool name reads as a delete or a remove, which no
// catalog write may be. Leading characters other than letters are skipped, as the offered name
// drops them too.
func destructiveMCPTool(name string) bool {
	lowered := strings.TrimLeftFunc(strings.ToLower(name), func(r rune) bool { return r < 'a' || r > 'z' })
	return strings.HasPrefix(lowered, "delete") || strings.HasPrefix(lowered, "remove")
}

func (e mcpSuggestionsEntry) validate(server string, tools []MCPTool) (MCPSuggestions, error) {
	index := slices.IndexFunc(tools, func(tool MCPTool) bool { return tool.Name == e.Tool })
	if index < 0 {
		return MCPSuggestions{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q suggestions names a tool it does not allowlist", server)
	}
	if !tools[index].Write {
		return MCPSuggestions{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q suggestions tool %q is not a write tool", server, e.Tool)
	}
	for _, tool := range tools {
		if MCPToolNameTail(tool.Name) == MCPSuggestionProjectTool {
			return MCPSuggestions{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q allowlists %q, whose name is taken by the suggestion project tool", server, tool.Name)
		}
	}
	named := map[string]struct{}{}
	for _, argument := range []string{e.Title, e.Details, e.Project} {
		if !validMCPArgumentName(argument) {
			return MCPSuggestions{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q suggestions needs title, details, and project argument names of at most %d characters without whitespace", server, maxMCPArgumentNameLength)
		}
		if _, repeated := named[argument]; repeated {
			return MCPSuggestions{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q suggestions names argument %q twice", server, argument)
		}
		named[argument] = struct{}{}
	}
	if len(e.Constants) > maxMCPConstants {
		return MCPSuggestions{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q suggestions has more than %d constants", server, maxMCPConstants)
	}
	size := 0
	constants := make(map[string]json.RawMessage, len(e.Constants))
	for name, value := range e.Constants {
		if !validMCPArgumentName(name) {
			return MCPSuggestions{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q suggestions has a constant name that is empty, longer than %d characters, or contains whitespace", server, maxMCPArgumentNameLength)
		}
		if _, overlaps := named[name]; overlaps {
			return MCPSuggestions{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q suggestions constant %q is also a named argument", server, name)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, value); err != nil || MCPConstantKind(compact.Bytes()) == "" {
			return MCPSuggestions{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q suggestions constant %q must be a string, a number, or a boolean", server, name)
		}
		size += len(name) + compact.Len()
		constants[name] = json.RawMessage(compact.Bytes())
	}
	if size > maxMCPConstantsBytes {
		return MCPSuggestions{}, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q suggestions constants are larger than %d bytes", server, maxMCPConstantsBytes)
	}
	return MCPSuggestions{Tool: e.Tool, Title: e.Title, Details: e.Details, Project: e.Project, Constants: constants}, nil
}

// MCPConstantKind is the JSON Schema type of a suggestions constant, "integer" for a whole number,
// or "" for a value that is not a string, a number, or a boolean.
func MCPConstantKind(value json.RawMessage) string {
	var decoded any
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	if decoder.Decode(&decoded) != nil {
		return ""
	}
	switch typed := decoded.(type) {
	case string:
		return "string"
	case bool:
		return "boolean"
	case json.Number:
		if _, err := typed.Int64(); err == nil {
			return "integer"
		}
		return "number"
	default:
		return ""
	}
}

func validMCPArgumentName(name string) bool {
	return name != "" && utf8.RuneCountInString(name) <= maxMCPArgumentNameLength && !hasSpaceOrControl(name) && singleLine(name)
}

// MCPToolNameTail is the part of the name the MCP connector offers a remote tool under that follows
// mcp_<server>_: the name lowered, with every run of other characters than letters and digits made
// one underscore.
func MCPToolNameTail(remote string) string {
	var builder strings.Builder
	separated := true
	for _, r := range strings.ToLower(remote) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			builder.WriteRune(r)
			separated = false
		} else if !separated {
			builder.WriteByte('_')
			separated = true
		}
	}
	return strings.TrimRight(builder.String(), "_")
}

func (e mcpServerEntry) principals() ([]string, error) {
	if e.Principals == nil {
		return nil, nil
	}
	if len(e.Principals) == 0 {
		return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q lists no principals; omit principals to allow everyone", e.Name)
	}
	seen := make(map[string]struct{}, len(e.Principals))
	principals := make([]string, 0, len(e.Principals))
	for _, principal := range e.Principals {
		principal = strings.TrimSpace(principal)
		if !nasPrincipalPattern.MatchString(principal) {
			return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q lists %q, which is not a principal ID", e.Name, principal)
		}
		if _, duplicate := seen[principal]; duplicate {
			return nil, fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: %q lists principal %q twice", e.Name, principal)
		}
		seen[principal] = struct{}{}
		principals = append(principals, principal)
	}
	return principals, nil
}
