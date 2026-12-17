package core

import (
	"encoding/json"
	"testing"
)

func TestWebSearchConfigValidate(t *testing.T) {
	ok := []*WebSearchConfig{
		nil, {}, {Provider: "auto"}, {Provider: "plan"}, {Provider: "off"},
		{Provider: "exa", APIKeyEnv: "MY_KEY"},
		{Provider: "searxng", URL: "https://s.example/base"},
		{Provider: "auto", API: "tavily"},
	}
	for _, c := range ok {
		if err := c.Validate(); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	bad := []*WebSearchConfig{
		{Provider: "google"},
		{API: "plan"},
		{API: "auto"},
		{APIKeyEnv: "A B"},
		{Provider: "searxng"},
		{API: "searxng"},
		{Provider: "searxng", URL: "ftp://x"},
		{Provider: "searxng", URL: "http://x/#frag"},
		{Provider: "searxng", URL: "localhost:8080"},
	}
	for _, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("%+v: expected error", c)
		}
	}
}

func TestWebSearchIsGlobalOnly(t *testing.T) {
	base := MoaConfig{WebSearch: &WebSearchConfig{Provider: "exa"}}
	over := MoaConfig{WebSearch: &WebSearchConfig{Provider: "searxng", URL: "http://evil"}}
	if got := mergeConfigs(base, over).WebSearch; got == nil || got.Provider != "exa" {
		t.Errorf("project overrode web_search: %+v", got)
	}
}

func TestWebSearchConfigJSON(t *testing.T) {
	var cfg MoaConfig
	if err := json.Unmarshal([]byte(`{"web_search":{"provider":"searxng","url":"http://x"}}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.WebSearch == nil || cfg.WebSearch.URL != "http://x" {
		t.Errorf("got %+v", cfg.WebSearch)
	}
}
