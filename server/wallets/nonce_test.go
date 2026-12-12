package wallets

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/rlock"
)

// Lock behaviour is tested in rlock; wallets add the busy error.
func TestLockWalletTimeout(t *testing.T) {
	ctx := context.Background()
	l := rlock.NewLocker(nil, nil)
	release, err := lockWallet(ctx, l, "w", time.Second)
	require.NoError(t, err)
	_, err = lockWallet(ctx, l, "w", 50*time.Millisecond)
	assert.ErrorIs(t, err, errLockTimeout)
	release()
}
