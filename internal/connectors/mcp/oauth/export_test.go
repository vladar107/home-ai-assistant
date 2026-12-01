package oauth

import "net/http"

// Client is the guarded HTTP client, for a test that sends its own request through the guard.
func (g *Guard) Client() *http.Client { return g.client }

var (
	CanonicalResource = canonicalResource
	EntryResource     = entryResource
	RecordedClient    = recordedClient
)
