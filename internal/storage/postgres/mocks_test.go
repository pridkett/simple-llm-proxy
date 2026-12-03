package postgres

import (
	"github.com/pwagstro/simple_llm_proxy/internal/storage/testutil"
	"testing"
)

func TestMockRetention(t *testing.T) {
	ctx, s, _ := newTestStorage(t)
	testutil.MockContract(t, ctx, s)
}
