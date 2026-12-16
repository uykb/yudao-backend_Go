package surveillance

import (
	"fmt"
	"strings"

	domain "yw-attendance-engine/internal/domain/surveillance"
)

// NewProvider instantiates a SurveillanceProvider matching cfg.ProviderCode ("mock" | "isc" | "mediamtx").
func NewProvider(cfg domain.ProviderConfig, appSecretPlain string) (domain.SurveillanceProvider, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.ProviderCode)) {
	case "", "mock":
		return NewMockAdapter(), nil
	case "isc":
		return NewISCAdapter(cfg.APIBaseURL, cfg.PublicWSSURL, cfg.AppKey, appSecretPlain, cfg.FactoryCode, cfg.ExtraConfigJSON)
	case "mediamtx":
		return NewMediaMTXAdapter(cfg.APIBaseURL, cfg.PublicWSSURL, cfg.FactoryCode)
	default:
		return nil, fmt.Errorf("unsupported surveillance providerCode: %s", cfg.ProviderCode)
	}
}
