package hubcontrol

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

var releaseLockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
end
return 0
`)

// TryAcquireIntervalLock claims a Redis SetNX lock for the given TTL so only a single Hub
// replica runs a periodic background job (e.g. UsageGuard sweep, RetentionReaper, or
// ResetExpiredFreeUsage) per scheduling interval.
// When rdb is nil (local dev / unit tests), it returns true so execution proceeds normally.
func TryAcquireIntervalLock(ctx context.Context, rdb *redis.Client, key string, ttl time.Duration) bool {
	if rdb == nil {
		return true
	}
	if ttl <= 0 {
		ttl = time.Minute
	}
	lockCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ok, err := rdb.SetNX(lockCtx, key, uuid.NewString(), ttl).Result()
	if err != nil {
		return false
	}
	return ok
}

// AcquireDistributedLock acquires a Redis SetNX lock and returns a release function that safely
// deletes the key only if still owned by this caller.
func AcquireDistributedLock(ctx context.Context, rdb *redis.Client, key string, ttl time.Duration) (release func(), acquired bool) {
	if rdb == nil {
		return func() {}, true
	}
	if ttl <= 0 {
		ttl = time.Minute
	}
	token := uuid.NewString()
	lockCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ok, err := rdb.SetNX(lockCtx, key, token, ttl).Result()
	if err != nil || !ok {
		return func() {}, false
	}
	return func() {
		relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer relCancel()
		_ = releaseLockScript.Run(relCtx, rdb, []string{key}, token).Err()
	}, true
}
