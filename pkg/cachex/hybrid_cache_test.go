package cachex

import (
	"fmt"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/samber/hot"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHybridCacheGetMany(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	for _, useRedis := range []bool{true, false} {
		t.Run(fmt.Sprintf("redis=%t", useRedis), func(t *testing.T) {
			cache := NewHybridCache(HybridCacheConfig[int]{
				Namespace:    "test:v1",
				Redis:        client,
				RedisCodec:   IntCodec{},
				RedisEnabled: func() bool { return useRedis },
				Memory:       func() *hot.HotCache[string, int] { return hot.NewHotCache[string, int](hot.LRU, 10).Build() },
			})
			require.NoError(t, cache.SetWithTTL("a", 1, time.Minute))
			require.NoError(t, cache.SetWithTTL("b", 2, time.Minute))
			if useRedis {
				require.NoError(t, server.Set("test:v1:broken", "not a number"))
			}

			found, err := cache.GetMany([]string{"a", "missing", "broken", "b"})
			require.NoError(t, err)
			assert.Equal(t, map[string]int{"a": 1, "b": 2}, found)

			found, err = cache.GetMany(nil)
			require.NoError(t, err)
			assert.Empty(t, found)
		})
	}
}
