// Package observability owns the warehouse's correlation context and safe JSON output.
package observability

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
)

type correlationKey struct{}

// NormalizeCorrelationID matches Shop's HTTP ingress contract, including rejecting zero.
func NormalizeCorrelationID(value string) (string, bool) {
	if len(value) != 32 || value == strings.Repeat("0", 32) {
		return "", false
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", false
	}
	return strings.ToLower(value), true
}

func NewCorrelationID() (string, error) {
	for {
		var value [16]byte
		if _, err := rand.Read(value[:]); err != nil {
			return "", err
		}
		if value != [16]byte{} {
			return hex.EncodeToString(value[:]), nil
		}
	}
}

func WithCorrelationID(ctx context.Context, id string) context.Context {
	if normalized, ok := NormalizeCorrelationID(id); ok {
		return context.WithValue(ctx, correlationKey{}, normalized)
	}
	return ctx
}

func CorrelationID(ctx context.Context) string {
	id, _ := ctx.Value(correlationKey{}).(string)
	return id
}
