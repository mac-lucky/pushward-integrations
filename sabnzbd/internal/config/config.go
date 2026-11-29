package config

import (
	"fmt"
	"os"
	"time"

	sharedconfig "github.com/mac-lucky/pushward-integrations/shared/config"
	"github.com/mac-lucky/pushward-integrations/shared/pushward"
)

type Config struct {
	Server   sharedconfig.ServerConfig   `yaml:"server"`
	SABnzbd  SABnzbdConfig               `yaml:"sabnzbd"`
	PushWard sharedconfig.PushWardConfig `yaml:"pushward"`
	Polling  PollingConfig               `yaml:"polling"`
}

type SABnzbdConfig struct {
	URL           string                      `yaml:"url"`
	APIKey        string                      `yaml:"api_key"`
	WebhookSecret string                      `yaml:"webhook_secret"`
	Template      string                      `yaml:"template"`
	Timeline      sharedconfig.TimelineConfig `yaml:"timeline"`
}

type PollingConfig struct {
	Interval time.Duration `yaml:"interval"`
}

func Load(path string) (*Config, error) {
	cfg := &Config{
		Server: sharedconfig.ServerConfig{
			Address: ":8090",
		},
		PushWard: sharedconfig.DefaultPushWardConfig(),
		Polling: PollingConfig{
			Interval: 5 * time.Second,
		},
	}

	if err := sharedconfig.LoadYAML(path, cfg); err != nil {
		return nil, err
	}

	// Integration-specific env overrides
	cfg.Server.ApplyEnvOverrides()
	if v := os.Getenv("PUSHWARD_SABNZBD_URL"); v != "" {
		cfg.SABnzbd.URL = v
	}
	if v := os.Getenv("PUSHWARD_SABNZBD_API_KEY"); v != "" {
		cfg.SABnzbd.APIKey = v
	}
	if v := os.Getenv("PUSHWARD_SABNZBD_WEBHOOK_SECRET"); v != "" {
		cfg.SABnzbd.WebhookSecret = v
	}
	if v := os.Getenv("PUSHWARD_SABNZBD_TEMPLATE"); v != "" {
		cfg.SABnzbd.Template = v
	}
	if cfg.SABnzbd.Template == "" {
		cfg.SABnzbd.Template = "generic"
	}
	if cfg.SABnzbd.Timeline.Smoothing == nil {
		smoothing := true
		cfg.SABnzbd.Timeline.Smoothing = &smoothing
	}
	if cfg.SABnzbd.Timeline.Scale == "" {
		cfg.SABnzbd.Timeline.Scale = "linear"
	}
	if cfg.SABnzbd.Timeline.Decimals == nil {
		decimals := 0
		cfg.SABnzbd.Timeline.Decimals = &decimals
	}
	if err := sharedconfig.EnvDuration("PUSHWARD_POLL_INTERVAL", &cfg.Polling.Interval); err != nil {
		return nil, err
	}

	// Shared PushWard env overrides
	if err := cfg.PushWard.ApplyEnvOverrides(); err != nil {
		return nil, err
	}

	// Integration-specific validation
	if cfg.Polling.Interval < time.Second {
		return nil, fmt.Errorf("polling.interval must be at least 1s (got %v)", cfg.Polling.Interval)
	}
	if cfg.SABnzbd.URL == "" {
		return nil, fmt.Errorf("sabnzbd.url is required (set PUSHWARD_SABNZBD_URL)")
	}
	if cfg.SABnzbd.APIKey == "" {
		return nil, fmt.Errorf("sabnzbd.api_key is required (set PUSHWARD_SABNZBD_API_KEY)")
	}
	switch cfg.SABnzbd.Template {
	case pushward.TemplateGeneric, pushward.TemplateTimeline, pushward.TemplateQueue:
	default:
		return nil, fmt.Errorf("sabnzbd.template must be generic, timeline or queue (got %q)", cfg.SABnzbd.Template)
	}

	// Shared validation
	if err := cfg.PushWard.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}
