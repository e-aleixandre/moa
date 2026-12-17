package core

import (
	"fmt"
	"net/url"
	"strings"
)

// Web search providers accepted in WebSearchConfig.Provider.
const (
	WebSearchAuto    = "auto"
	WebSearchPlan    = "plan"
	WebSearchExa     = "exa"
	WebSearchBrave   = "brave"
	WebSearchTavily  = "tavily"
	WebSearchSearxng = "searxng"
	WebSearchOff     = "off"
)

// WebSearchConfig configures the web_search tool (global-only: a repository
// must not choose where the user's queries are sent).
//
// Provider "" or "auto" tries the connected plans first and then the API named
// by API (or the legacy brave_api_key). A queried API is never guessed from
// the environment: it is only used when the user names it.
type WebSearchConfig struct {
	Provider  string `json:"provider,omitempty"`    // auto (default), plan, exa, brave, tavily, searxng, off.
	API       string `json:"api,omitempty"`         // exa, brave, tavily or searxng: the API "auto" falls back to after plans.
	APIKey    string `json:"api_key,omitempty"`     // Key of the chosen API. Overrides api_key_env.
	APIKeyEnv string `json:"api_key_env,omitempty"` // Environment variable holding the key (default EXA_API_KEY, BRAVE_API_KEY or TAVILY_API_KEY).
	URL       string `json:"url,omitempty"`         // Base URL of the searxng instance.
}

// IsAPIProvider reports whether name is a dedicated search API.
func IsAPIProvider(name string) bool {
	switch name {
	case WebSearchExa, WebSearchBrave, WebSearchTavily, WebSearchSearxng:
		return true
	}
	return false
}

// DefaultAPIKeyEnv is the environment variable read when api_key_env is unset.
func DefaultAPIKeyEnv(provider string) string {
	switch provider {
	case WebSearchExa:
		return "EXA_API_KEY"
	case WebSearchBrave:
		return "BRAVE_API_KEY"
	case WebSearchTavily:
		return "TAVILY_API_KEY"
	}
	return ""
}

// Validate checks the block. A nil receiver is valid (not configured).
func (c *WebSearchConfig) Validate() error {
	if c == nil {
		return nil
	}
	switch c.Provider {
	case "", WebSearchAuto, WebSearchPlan, WebSearchOff:
	default:
		if !IsAPIProvider(c.Provider) {
			return fmt.Errorf("web_search.provider %q: want auto, plan, exa, brave, tavily, searxng or off", c.Provider)
		}
	}
	if c.API != "" && !IsAPIProvider(c.API) {
		return fmt.Errorf("web_search.api %q: want exa, brave, tavily or searxng", c.API)
	}
	if strings.ContainsAny(c.APIKeyEnv, " \t=") {
		return fmt.Errorf("web_search.api_key_env must name an environment variable")
	}
	if c.URL != "" {
		u, err := url.Parse(c.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Fragment != "" || strings.Contains(c.URL, "#") {
			return fmt.Errorf("web_search.url must be an http:// or https:// URL without a fragment")
		}
	}
	if c.Provider == WebSearchSearxng || c.API == WebSearchSearxng {
		if c.URL == "" {
			return fmt.Errorf("web_search.url is required for searxng")
		}
	}
	return nil
}
