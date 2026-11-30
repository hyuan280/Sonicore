package cache

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

var ErrRefreshTokenInvalid = errors.New("refresh token not found or expired")

type TokenStore struct {
	vk *Valkey
}

func NewTokenStore(vk *Valkey) *TokenStore {
	return &TokenStore{vk: vk}
}

func (s *TokenStore) Generate() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *TokenStore) Store(ctx context.Context, userID, refreshToken string, ttl time.Duration) error {
	hash := s.hash(refreshToken)
	pipe := s.vk.client.Pipeline()
	pipe.Set(ctx, s.vk.key("rt:"+hash), userID, ttl)
	pipe.SAdd(ctx, s.vk.key("user_rt:"+userID), hash)
	pipe.Expire(ctx, s.vk.key("user_rt:"+userID), ttl)
	_, err := pipe.Exec(ctx)
	return err
}

func (s *TokenStore) Validate(ctx context.Context, refreshToken string) (string, error) {
	hash := s.hash(refreshToken)
	userID, err := s.vk.client.Get(ctx, s.vk.key("rt:"+hash)).Result()
	if errors.Is(err, redis.Nil) {
		return "", ErrRefreshTokenInvalid
	}
	return userID, err
}

func (s *TokenStore) Rotate(ctx context.Context, userID, previous, replacement string, ttl time.Duration) error {
	oldHash, newHash := s.hash(previous), s.hash(replacement)
	oldKey := s.vk.key("rt:" + oldHash)
	err := s.vk.client.Watch(ctx, func(tx *redis.Tx) error {
		owner, err := tx.Get(ctx, oldKey).Result()
		if errors.Is(err, redis.Nil) {
			return ErrRefreshTokenInvalid
		}
		if err != nil {
			return err
		}
		if owner != userID {
			return ErrRefreshTokenInvalid
		}
		_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			index := s.vk.key("user_rt:" + userID)
			pipe.Del(ctx, oldKey)
			pipe.Set(ctx, s.vk.key("rt:"+newHash), userID, ttl)
			pipe.SRem(ctx, index, oldHash)
			pipe.SAdd(ctx, index, newHash)
			pipe.Expire(ctx, index, ttl)
			return nil
		})
		return err
	}, oldKey)
	if errors.Is(err, redis.TxFailedErr) {
		return ErrRefreshTokenInvalid
	}
	return err
}

// RevokeAllForToken authenticates logout with the refresh credential itself.
// The script also serializes revocation against refresh rotation.
var revokeRefreshFamily = redis.NewScript(`
	local user = redis.call('GET', KEYS[1])
	if not user then return 0 end
	local index = ARGV[1] .. user
	for _, hash in ipairs(redis.call('SMEMBERS', index)) do
		redis.call('DEL', ARGV[2] .. hash)
	end
	redis.call('DEL', KEYS[1], index)
	return 1
`)

func (s *TokenStore) RevokeAllForToken(ctx context.Context, token string) error {
	return revokeRefreshFamily.Run(ctx, s.vk.client, []string{s.vk.key("rt:" + s.hash(token))},
		s.vk.key("user_rt:"), s.vk.key("rt:")).Err()
}

func (s *TokenStore) Revoke(ctx context.Context, refreshToken string) error {
	hash := s.hash(refreshToken)
	userID, err := s.vk.client.GetDel(ctx, s.vk.key("rt:"+hash)).Result()
	if err != nil {
		return nil
	}
	s.vk.client.SRem(ctx, s.vk.key("user_rt:"+userID), hash)
	return nil
}

func (s *TokenStore) RevokeAll(ctx context.Context, userID string) error {
	members, err := s.vk.client.SMembers(ctx, s.vk.key("user_rt:"+userID)).Result()
	if err != nil {
		return err
	}

	if len(members) > 0 {
		keys := make([]string, len(members))
		for i, h := range members {
			keys[i] = s.vk.key("rt:" + h)
		}
		s.vk.client.Del(ctx, keys...)
	}

	s.vk.client.Del(ctx, s.vk.key("user_rt:"+userID))
	return nil
}

func (s *TokenStore) hash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}
