package surveillance

import (
	"fmt"
	"strings"

	domain "yw-attendance-engine/internal/domain/surveillance"
)

// NewProvider instantiates a SurveillanceProvider matching cfg.ProviderCode ("mock" | "isc" | "mediamtx" | "video_gateway").
func NewProvider(cfg domain.ProviderConfig, appSecretPlain string) (domain.SurveillanceProvider, error) {
	return NewProviderWithSecrets(cfg, appSecretPlain, "")
}

// NewProviderWithSecrets instantiates a SurveillanceProvider passing both appSecret and webhookSecret (e.g. media HMAC secret).
func NewProviderWithSecrets(cfg domain.ProviderConfig, appSecretPlain, webhookSecretPlain string) (domain.SurveillanceProvider, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.ProviderCode)) {
	case "", "mock":
		return NewMockAdapter(), nil
	case "isc":
		return NewISCAdapter(cfg.APIBaseURL, cfg.PublicWSSURL, cfg.AppKey, appSecretPlain, cfg.FactoryCode, cfg.ExtraConfigJSON)
	case "mediamtx":
		return NewMediaMTXAdapter(cfg.APIBaseURL, cfg.PublicWSSURL, cfg.FactoryCode)
	case "video_gateway":
		return NewVideoGatewayAdapter(cfg.APIBaseURL, cfg.PublicWSSURL, appSecretPlain, webhookSecretPlain, cfg.FactoryCode, cfg.ExtraConfigJSON)
	default:
		return nil, fmt.Errorf("unsupported surveillance providerCode: %s", cfg.ProviderCode)
	}
}
