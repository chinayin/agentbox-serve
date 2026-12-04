package reqctx

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContext_Values_RoundTrip(t *testing.T) {
	ctx := context.Background()
	ctx = WithRequestID(ctx, "req_123")
	ctx = WithTraceID(ctx, "0123456789abcdef0123456789abcdef")
	ctx = WithHop(ctx, 2)

	rid, ok := RequestIDFrom(ctx)
	require.True(t, ok)
	assert.Equal(t, "req_123", rid)

	tid, ok := TraceIDFrom(ctx)
	require.True(t, ok)
	assert.Equal(t, "0123456789abcdef0123456789abcdef", tid)

	hop, ok := HopFrom(ctx)
	require.True(t, ok)
	assert.Equal(t, 2, hop)
}

func TestTraceparent_ParseAndFormat(t *testing.T) {
	tests := []struct {
		name   string
		header string
		want   string
	}{
		{
			name:   "valid w3c traceparent",
			header: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
			want:   "4bf92f3577b34da6a3ce929d0e0e4736",
		},
		{
			name:   "invalid segment count",
			header: "00-4bf92f3577b34da6a3ce929d0e0e4736",
			want:   "",
		},
		{
			name:   "non-hex trace id",
			header: "00-zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz-00f067aa0ba902b7-01",
			want:   "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ParseTraceparent(tc.header))
		})
	}

	formatted := FormatTraceparent("4bf92f3577b34da6a3ce929d0e0e4736")
	assert.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", ParseTraceparent(formatted))
}

func TestContextHandler_Handle_AttachesIDs(t *testing.T) {
	var buf bytes.Buffer
	base := slog.NewJSONHandler(&buf, nil)
	logger := slog.New(ContextHandler{Handler: base})

	ctx := WithHop(WithTraceID(WithRequestID(context.Background(), "req_abc"), "4bf92f3577b34da6a3ce929d0e0e4736"), 1)
	logger.InfoContext(ctx, "hello")

	var rec map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rec))
	assert.Equal(t, "req_abc", rec["request_id"])
	assert.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", rec["trace_id"])
	assert.Equal(t, float64(1), rec["a2a_hop"])
}
