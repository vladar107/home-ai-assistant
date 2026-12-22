package oauth

import "net/http"

func (g *Guard) Client() *http.Client { return g.client }

var (
	CanonicalResource = canonicalResource
	EntryResource     = entryResource
	RecordedClient    = recordedClient
)
