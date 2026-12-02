package config

import (
	"fmt"
	"net/url"
	"time"
)

const (
	defaultURLTestTolerance = 50
	minURLTestInterval      = 30 * time.Second
)

type URLTestOptions struct {
	URL       string `json:"url"`
	Interval  string `json:"interval"`
	Tolerance uint16 `json:"tolerance"`
}

func DefaultURLTest() URLTestOptions {
	return URLTestOptions{URL: DefaultURLTestProbe, Interval: "5m", Tolerance: defaultURLTestTolerance}
}

// Normalize upgrades stored settings that predate the interval floor.
func (o *URLTestOptions) Normalize() {
	if *o == (URLTestOptions{}) {
		*o = DefaultURLTest()
	} else if d, err := time.ParseDuration(o.Interval); err == nil && d < minURLTestInterval {
		o.Interval = minURLTestInterval.String()
	}
}

func (o URLTestOptions) Validate() error {
	u, err := url.Parse(o.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return fmt.Errorf("укажите полный HTTPS URL с именем хоста")
	}
	d, err := time.ParseDuration(o.Interval)
	if err != nil || d < minURLTestInterval || d > 30*time.Minute {
		return fmt.Errorf("интервал должен быть от 30s до 30m включительно")
	}
	if o.Tolerance == 0 {
		return fmt.Errorf("порог переключения должен быть от 1 до 65535 мс")
	}
	return nil
}

func (o URLTestOptions) outbound(tags []string) map[string]any {
	if o == (URLTestOptions{}) {
		o = DefaultURLTest()
	}
	out := map[string]any{
		"type": "urltest", "tag": OutboundAutoTag, "outbounds": tags,
		"url": o.URL, "interval": o.Interval,
	}
	// Preserve the bytes of pre-urltest-settings configs for MCP previews.
	if o.Tolerance != defaultURLTestTolerance {
		out["tolerance"] = o.Tolerance
	}
	return out
}
