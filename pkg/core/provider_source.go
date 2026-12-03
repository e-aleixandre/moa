package core

import (
	"context"
	"time"
)

// ProviderSource records provenance, never tokens or reusable authorization.
// A continuation binding is checked against the Store again at dispatch.
type ProviderSource struct {
	Kind                 string     `json:"kind"`
	PrimaryGeneration    string     `json:"primary_generation,omitempty"`
	BackupGeneration     string     `json:"backup_generation,omitempty"`
	WireProfile          string     `json:"wire_profile,omitempty"`
	Provider             string     `json:"provider,omitempty"`
	Model                string     `json:"model,omitempty"`
	OAuthNotBefore       *time.Time `json:"oauth_not_before,omitempty"`
	OAuthQuotaObservedAt *time.Time `json:"oauth_quota_observed_at,omitempty"`
	EstimatedCost        *float64   `json:"estimated_cost,omitempty"`
	UsageComplete        bool       `json:"usage_complete,omitempty"`
	// InputTransformations names each known transformation the provider
	// applied to the request's input, once, in the order first reported.
	// Messages saved before 12/2026 repeat a value once per occurrence.
	InputTransformations []string `json:"input_transformations,omitempty"`
	// InputTransformationCounts holds how many times each value that was
	// reported more than once occurred; a value absent from it occurred once.
	// Anthropic reports one per dropped thinking block, so a long session
	// repeated the same value for every earlier turn on every reply.
	InputTransformationCounts map[string]int `json:"input_transformation_counts,omitempty"`
	Account                   int            `json:"account,omitempty"` // 1-based place in the plan chain; omitted for the first
}

type ProviderDispatch func(context.Context, ProviderSource) error
