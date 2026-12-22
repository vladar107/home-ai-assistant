package app

import (
	"net/http"

	"github.com/vladar107/home-ai-assistant/internal/events"
	"github.com/vladar107/home-ai-assistant/internal/health"
)

func httpHandler(checker health.ReadinessChecker, telemetry health.Telemetry, eventsService *events.Service) http.Handler {
	mux := http.NewServeMux()
	healthHandler := health.Handler(checker, telemetry)
	mux.Handle("/healthz", healthHandler)
	mux.Handle("/readyz", healthHandler)
	if eventsService != nil {
		events.Register(mux, eventsService, telemetry)
	}
	return mux
}
