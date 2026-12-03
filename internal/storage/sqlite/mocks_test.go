package sqlite

import (
	"context"
	"github.com/pwagstro/simple_llm_proxy/internal/storage/testutil"
	"testing"
)

func TestMockRetention(t *testing.T) {
	testutil.MockContract(t, context.Background(), newTestStorage(t))
}
