package judgment

import (
	"context"

	"github.com/vladar107/home-ai-assistant/internal/integration"
)

var (
	OptInSwitch = integration.Switch{Integration: "typesafe", Name: "Safety checks"}
	// Apart from the safety checks, because a photo leaves the process unredacted.
	PhotoSwitch = integration.Switch{Integration: "photochecks", Name: "Photo checks"}
)

func NewOptIn(switches integration.SwitchReader) OptIn {
	return switchOptIn{switches: switches, optIn: OptInSwitch}
}

func NewPhotoOptIn(switches integration.SwitchReader) OptIn {
	return switchOptIn{switches: switches, optIn: PhotoSwitch}
}

type switchOptIn struct {
	switches integration.SwitchReader
	optIn    integration.Switch
}

func (o switchOptIn) JudgmentsEnabled(ctx context.Context, principalID string) (bool, error) {
	return o.switches.Enabled(ctx, principalID, o.optIn)
}
