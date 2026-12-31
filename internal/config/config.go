// Package config contains function for loading and managing the nimbus config.
package config

import (
	"fmt"
	"time"

	"github.com/caarlos0/env/v11"
)

type Database struct {
	Host     string `env:"DB_HOST,required"`
	Port     string `env:"DB_PORT" envDefault:"5432"`
	Name     string `env:"DB_NAME,required"`
	User     string `env:"DB_USER,required"`
	Password string `env:"DB_PASSWORD,required"`
}

type Config struct {
	Namespace             string        `env:"NIMBUS_NAMESPACE" envDefault:"nimbus"`
	ServiceAccount        string        `env:"NIMBUS_SERVICE_ACCOUNT" envDefault:"nimbus-sa"`
	RegistryPullSecret    string        `env:"NIMBUS_REGISTRY_PULL_SECRET"`
	PreviewStorageClass   string        `env:"NIMBUS_PREVIEW_STORAGE_CLASS"`
	CleanupTimeout        time.Duration `env:"NIMBUS_CLEANUP_TIMEOUT" envDefault:"3m"`
	ImageRefreshInterval  time.Duration `env:"NIMBUS_IMAGE_REFRESH_INTERVAL" envDefault:"5s"`
	GatewayName           string        `env:"ENVOY_GATEWAY_NAME" envDefault:"edge"`
	GatewayNamespace      string        `env:"ENVOY_GATEWAY_NAMESPACE" envDefault:"envoy-gateway-system"`
	GatewayHTTPListener   string        `env:"ENVOY_HTTP_LISTENER" envDefault:"http"`
	RouteHelperImage      string        `env:"NIMBUS_ROUTE_HELPER_IMAGE"`
	RouteReadyTimeout     int           `env:"ENVOY_READY_TIMEOUT_SECONDS" envDefault:"180"`
	Environment           string        `env:"ENVIRONMENT" envDefault:"development"`
	Domain                string        `env:"DOMAIN,required"`
	PreviewDomain         string        `env:"NIMBUS_PREVIEW_DOMAIN"`
	PreviewTLSSecret      string        `env:"NIMBUS_PREVIEW_TLS_SECRET"`
	LegacyPreviewProjects []string      `env:"NIMBUS_LEGACY_PREVIEW_PROJECTS"`
	NimbusStorageClass    string        `env:"NIMBUS_STORAGE_CLASS"`
	LogLevel              string        `env:"LOG_LEVEL" envDefault:"debug"`
	Database              Database      `envPrefix:""`
}

func Load() (*Config, error) {
	var cfg Config
	if err := env.Parse(&cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	if cfg.ImageRefreshInterval <= 0 {
		return nil, fmt.Errorf("NIMBUS_IMAGE_REFRESH_INTERVAL must be a positive duration")
	}
	if cfg.CleanupTimeout <= 0 {
		return nil, fmt.Errorf("NIMBUS_CLEANUP_TIMEOUT must be a positive duration")
	}
	return &cfg, nil
}
