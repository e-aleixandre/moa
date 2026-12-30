// Package compat implements external OpenAI-compatible providers declared by
// the user (core.CustomProvider): Chat Completions by default, or the
// Responses API through the codec shared with OpenAI and xAI. Each instance uses
// the endpoint and key selected for the same dispatch.
package compat

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/e-aleixandre/moa/pkg/core"
	"github.com/e-aleixandre/moa/pkg/provider/responses"
	"github.com/e-aleixandre/moa/pkg/provider/retry"
	"github.com/e-aleixandre/moa/pkg/provider/sseutil"
)

const (
	StyleChatCompletions = "chat_completions"
	StyleResponses       = "responses"
)

// Provider talks to one user-configured OpenAI-compatible endpoint.
type Provider struct {
	id      string
	baseURL string
	style   string
	apiKey  string // may be empty: local servers often take no credential
	client  *http.Client
}

// New validates cp and returns its provider. apiKey may be empty.
func New(cp core.CustomProvider, apiKey string) (*Provider, error) {
	if err := cp.Normalize(); err != nil {
		return nil, err
	}
	return &Provider{
		id:      cp.ID,
		baseURL: cp.BaseURL,
		style:   cp.APIStyle,
		apiKey:  apiKey,
		client:  &http.Client{Timeout: 10 * time.Minute},
	}, nil
}

// WithHTTPClient replaces the HTTP client (test and proxy seam).
func (p *Provider) WithHTTPClient(c *http.Client) *Provider {
	p.client = c
	return p
}

// SupportsDocuments is false: Chat Completions has no portable document part.
func (*Provider) SupportsDocuments() bool { return false }

// Stream sends one streaming request.
func (p *Provider) Stream(ctx context.Context, req core.Request) (<-chan core.AssistantEvent, error) {
	apiKey := p.apiKey

	var (
		body     []byte
		endpoint string
		err      error
		dialect  responses.Dialect
	)
	if p.style == StyleResponses {
		endpoint = "/responses"
		if reasoningEffort(req) == "" {
			req.Options.ThinkingLevel = "" // no reasoning block at all
		}
		dialect = responses.Dialect{
			Provider:                p.id,
			Model:                   req.Model.ID,
			SupportsMaxOutputTokens: true,
			AllowedReasoningEfforts: core.ReasoningEffortsForModel(req.Model),
		}
		body, err = responses.BuildRequestBody(req, dialect)
	} else {
		endpoint = "/chat/completions"
		body, err = buildChatBody(req)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: building request: %w", p.id, err)
	}
	rb := retry.NewRequestBody(body)
	defer rb.Release()

	build := func() (*http.Request, error) {
		r, err := rb.NewRequest(ctx, http.MethodPost, p.baseURL+endpoint)
		if err != nil {
			return nil, err
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "text/event-stream")
		if apiKey != "" {
			r.Header.Set("Authorization", "Bearer "+apiKey)
		}
		return r, nil
	}
	resp, err := retry.Do(ctx, p.client, build, retry.DefaultPolicy, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%s: %s", p.id, redact(err.Error(), apiKey))
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close() //nolint:errcheck
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			// Reported by status only: an auth failure body can echo the key.
			return nil, &core.ProviderAuthError{Provider: p.id, Status: resp.StatusCode}
		}
		_, text := retry.ErrorBody(resp.Body)
		return nil, fmt.Errorf("%s: HTTP %d: %s", p.id, resp.StatusCode, redact(text, apiKey))
	}

	ch := make(chan core.AssistantEvent, 64)
	modelID := req.Model.ID
	provider := p.id
	go func() {
		defer resp.Body.Close() //nolint:errcheck
		defer close(ch)
		body := sseutil.NewIdleTimeoutReader(resp.Body, 5*time.Minute)
		if p.style == StyleResponses {
			// The shared consumer sanitizes upstream error text.
			responses.ConsumeStreamSanitized(ctx, body, ch, provider, modelID)
			return
		}
		consumeChat(ctx, body, ch, provider, modelID, apiKey)
	}()
	return ch, nil
}

func redact(s, secret string) string {
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "[redacted]")
}
