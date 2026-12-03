package storage

import "context"

// GeminiInteraction stores routing metadata for a Google-managed interaction.
// Owner is the proxy key ID (zero represents the master key).
type GeminiInteraction struct {
	ID, Alias, Model, Credential string
	Owner                        int64
}

type GeminiInteractions interface {
	SaveGeminiInteraction(context.Context, GeminiInteraction) error
	GetGeminiInteraction(context.Context, int64, string) (*GeminiInteraction, error)
	DeleteGeminiInteraction(context.Context, int64, string) error
	ClaimGeminiUsage(context.Context, int64, string) (bool, error)
}
