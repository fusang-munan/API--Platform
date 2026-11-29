package cache

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	ErrRateLimited         = errors.New("rate limited")
	ErrVerificationMissing = errors.New("verification missing")
	ErrVerificationInvalid = errors.New("verification invalid")
	ErrVerificationLocked  = errors.New("verification locked")
	ErrSessionMissing      = errors.New("session missing")
	ErrSessionReused       = errors.New("session reused")
	ErrSessionRevoked      = errors.New("session revoked")
	ErrRefreshInProgress   = errors.New("refresh rotation in progress")
	ErrInvitationMissing   = errors.New("invitation missing")
)

type Store struct {
	client          *redis.Client
	streamMaxLength int64
}

type verificationState struct {
	Hash        string    `json:"hash"`
	Attempts    int       `json:"attempts"`
	LockedUntil time.Time `json:"locked_until,omitempty"`
}

type Session struct {
	UserID      string `json:"user_id"`
	FamilyID    string `json:"family_id"`
	Identity    string `json:"identity,omitempty"`
	AuthVersion int64  `json:"auth_version,omitempty"`
}

type LoginChallenge struct {
	UserID      string `json:"user_id"`
	AuthVersion *int64 `json:"auth_version"`
}

type Invitation struct {
	Email       string `json:"email"`
	InviterID   string `json:"inviter_id"`
	AccountID   string `json:"account_id"`
	AuthVersion int64  `json:"auth_version"`
}

type Event struct {
	ID   string
	Type string
	Data string
}

func New(redisURL string, streamMaxLength int64) (*Store, error) {
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("parse REDIS_URL: %w", err)
	}
	options.ContextTimeoutEnabled = true
	return &Store{client: redis.NewClient(options), streamMaxLength: streamMaxLength}, nil
}

func (s *Store) Close() error {
	return s.client.Close()
}

func (s *Store) Ping(ctx context.Context) error {
	if err := s.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("ping Redis: %w", err)
	}
	return nil
}

func (s *Store) PutVerification(
	ctx context.Context,
	email, purpose string,
	hash []byte,
	ttl, cooldown time.Duration,
) error {
	cooldownKey := verificationCooldownKey(email, purpose)
	ok, err := s.client.SetNX(ctx, cooldownKey, "1", cooldown).Result()
	if err != nil {
		return fmt.Errorf("set verification cooldown: %w", err)
	}
	if !ok {
		return ErrRateLimited
	}
	state := verificationState{Hash: base64.RawURLEncoding.EncodeToString(hash)}
	payload, err := json.Marshal(state)
	if err != nil {
		_ = s.client.Del(ctx, cooldownKey).Err()
		return fmt.Errorf("encode verification state: %w", err)
	}
	if err := s.client.Set(ctx, verificationKey(email, purpose), payload, ttl).Err(); err != nil {
		_ = s.client.Del(ctx, cooldownKey).Err()
		return fmt.Errorf("store verification state: %w", err)
	}
	return nil
}

func (s *Store) DeleteVerification(ctx context.Context, email, purpose string) error {
	return s.client.Del(ctx, verificationKey(email, purpose), verificationCooldownKey(email, purpose)).Err()
}

func (s *Store) VerifyCode(
	ctx context.Context,
	email, purpose string,
	hash []byte,
	maxAttempts int,
	lockout time.Duration,
	consume bool,
) error {
	key := verificationKey(email, purpose)
	expected := base64.RawURLEncoding.EncodeToString(hash)
	for attempt := 0; attempt < 5; attempt++ {
		err := s.client.Watch(ctx, func(tx *redis.Tx) error {
			raw, err := tx.Get(ctx, key).Bytes()
			if errors.Is(err, redis.Nil) {
				return ErrVerificationMissing
			}
			if err != nil {
				return err
			}
			var state verificationState
			if err := json.Unmarshal(raw, &state); err != nil {
				return fmt.Errorf("decode verification state: %w", err)
			}
			now := time.Now().UTC()
			if state.LockedUntil.After(now) {
				return ErrVerificationLocked
			}
			if subtle.ConstantTimeCompare([]byte(state.Hash), []byte(expected)) == 1 {
				if !consume {
					return nil
				}
				_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
					pipe.Del(ctx, key)
					return nil
				})
				return err
			}
			state.Attempts++
			ttl, err := tx.TTL(ctx, key).Result()
			if err != nil {
				return err
			}
			if ttl <= 0 {
				return ErrVerificationMissing
			}
			if state.Attempts >= maxAttempts {
				state.LockedUntil = now.Add(lockout)
				if lockout > ttl {
					ttl = lockout
				}
			}
			updated, err := json.Marshal(state)
			if err != nil {
				return err
			}
			_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
				pipe.Set(ctx, key, updated, ttl)
				return nil
			})
			if err != nil {
				return err
			}
			if state.LockedUntil.After(now) {
				return ErrVerificationLocked
			}
			return ErrVerificationInvalid
		}, key)
		if errors.Is(err, redis.TxFailedErr) {
			continue
		}
		return err
	}
	return fmt.Errorf("verification state changed concurrently")
}

func (s *Store) CreateSession(ctx context.Context, tokenHash string, session Session, ttl time.Duration) error {
	payload, err := json.Marshal(session)
	if err != nil {
		return fmt.Errorf("encode refresh session: %w", err)
	}
	return s.client.Set(ctx, refreshKey(tokenHash), payload, ttl).Err()
}

func (s *Store) CreateLoginChallenge(ctx context.Context, tokenHash string, challenge LoginChallenge, ttl time.Duration) error {
	payload, err := json.Marshal(challenge)
	if err != nil {
		return fmt.Errorf("encode login challenge: %w", err)
	}
	return s.client.Set(ctx, loginChallengeKey(tokenHash), payload, ttl).Err()
}

func (s *Store) ConsumeLoginChallenge(ctx context.Context, tokenHash string) (LoginChallenge, error) {
	key := loginChallengeKey(tokenHash)
	raw, err := s.client.GetDel(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return LoginChallenge{}, ErrSessionMissing
	}
	if err != nil {
		return LoginChallenge{}, err
	}
	var challenge LoginChallenge
	if err := json.Unmarshal(raw, &challenge); err != nil {
		return LoginChallenge{}, fmt.Errorf("decode login challenge: %w", err)
	}
	return challenge, nil
}

const refreshInFlightTTL = 15 * time.Second

// Make completion and removal of the in-progress marker atomic. The HTTP
// handler completes the rotation before exposing the successor credentials.
var refreshTransition = redis.NewScript(`
local raw = redis.call('GET', KEYS[1])
local used = not raw
if used then
    raw = redis.call('GET', KEYS[2])
    if not raw then return {'missing', ''} end
end
local session = cjson.decode(raw)
local family = ARGV[1] .. session.family_id
if ARGV[2] == 'logout' then
    redis.call('SET', family, '1', 'PX', ARGV[3])
    redis.call('DEL', KEYS[1])
    return {'ok', ''}
end
if redis.call('EXISTS', family) == 1 then return {'revoked', ''} end
if ARGV[2] == 'complete' then
    if not used then return {'notrotated', ''} end
    redis.call('SET', KEYS[4], '1', 'PX', ARGV[3])
    redis.call('DEL', KEYS[3])
    return {'ok', ''}
end
if used then
    if redis.call('EXISTS', KEYS[4]) == 0 and redis.call('EXISTS', KEYS[3]) == 1 then
        return {'overlap', ''}
    end
    redis.call('SET', family, '1', 'PX', ARGV[3])
    return {'reused', ''}
end
if ARGV[2] == 'rotate' then
    redis.call('SET', KEYS[2], raw, 'PX', ARGV[3])
    redis.call('SET', KEYS[3], '1', 'PX', ARGV[4])
    redis.call('SET', KEYS[5], raw, 'PX', ARGV[5])
    redis.call('DEL', KEYS[1])
end
return {'ok', raw}
`)

func (s *Store) refreshTransition(ctx context.Context, action, tokenHash, nextHash string, ttl, retention time.Duration) (string, error) {
	keys := []string{
		refreshKey(tokenHash),
		usedRefreshKey(tokenHash),
		usedRefreshKey(tokenHash) + ":overlap",
		usedRefreshKey(tokenHash) + ":completed",
	}
	if action == "rotate" {
		keys = append(keys, refreshKey(nextHash))
	}
	result, err := refreshTransition.Run(ctx, s.client, keys, revokedFamilyKey(""), action,
		retention.Milliseconds(), refreshInFlightTTL.Milliseconds(), ttl.Milliseconds()).StringSlice()
	if err != nil {
		return "", err
	}
	if len(result) != 2 {
		return "", fmt.Errorf("invalid refresh transition result")
	}
	switch result[0] {
	case "ok":
		return result[1], nil
	case "missing":
		return "", ErrSessionMissing
	case "revoked":
		return "", ErrSessionRevoked
	case "reused":
		return "", ErrSessionReused
	case "overlap":
		return "", ErrRefreshInProgress
	case "notrotated":
		return "", ErrSessionMissing
	default:
		return "", fmt.Errorf("unknown refresh transition result")
	}
}

func (s *Store) GetSession(ctx context.Context, tokenHash string, retention time.Duration) (Session, error) {
	raw, err := s.refreshTransition(ctx, "read", tokenHash, "", 0, retention)
	if err != nil {
		return Session{}, err
	}
	var session Session
	if err := json.Unmarshal([]byte(raw), &session); err != nil {
		return Session{}, fmt.Errorf("decode refresh session: %w", err)
	}
	return session, nil
}

func (s *Store) RotateSession(ctx context.Context, oldHash, newHash string, ttl, retention time.Duration) error {
	_, err := s.refreshTransition(ctx, "rotate", oldHash, newHash, ttl, retention)
	return err
}

func (s *Store) CompleteRefresh(ctx context.Context, tokenHash string, retention time.Duration) error {
	_, err := s.refreshTransition(ctx, "complete", tokenHash, "", 0, retention)
	return err
}

func (s *Store) LogoutSession(ctx context.Context, tokenHash string, retention time.Duration) error {
	_, err := s.refreshTransition(ctx, "logout", tokenHash, "", 0, retention)
	if errors.Is(err, ErrSessionMissing) {
		return nil
	}
	return err
}

func (s *Store) SessionRevoked(ctx context.Context, familyID string) (bool, error) {
	exists, err := s.client.Exists(ctx, revokedFamilyKey(familyID)).Result()
	return exists > 0, err
}

func (s *Store) RevokeSessionFamily(ctx context.Context, familyID string, retention time.Duration) error {
	return s.client.Set(ctx, revokedFamilyKey(familyID), "1", retention).Err()
}

func (s *Store) PutInvitation(ctx context.Context, tokenHash string, invitation Invitation, ttl time.Duration) error {
	payload, err := json.Marshal(invitation)
	if err != nil {
		return err
	}
	return s.client.Set(ctx, invitationKey(tokenHash), payload, ttl).Err()
}

func (s *Store) ConsumeInvitation(ctx context.Context, tokenHash string) (Invitation, error) {
	raw, err := s.client.GetDel(ctx, invitationKey(tokenHash)).Bytes()
	if errors.Is(err, redis.Nil) {
		return Invitation{}, ErrInvitationMissing
	}
	if err != nil {
		return Invitation{}, err
	}
	var invitation Invitation
	if err := json.Unmarshal(raw, &invitation); err != nil {
		return Invitation{}, fmt.Errorf("decode invitation: %w", err)
	}
	return invitation, nil
}

func (s *Store) GetInvitation(ctx context.Context, tokenHash string) (Invitation, error) {
	raw, err := s.client.Get(ctx, invitationKey(tokenHash)).Bytes()
	if errors.Is(err, redis.Nil) {
		return Invitation{}, ErrInvitationMissing
	}
	if err != nil {
		return Invitation{}, err
	}
	var invitation Invitation
	if err := json.Unmarshal(raw, &invitation); err != nil {
		return Invitation{}, fmt.Errorf("decode invitation: %w", err)
	}
	return invitation, nil
}

func (s *Store) DeleteInvitation(ctx context.Context, tokenHash string) error {
	return s.client.Del(ctx, invitationKey(tokenHash)).Err()
}

func (s *Store) PublishUserEvent(ctx context.Context, userID, eventType string, payload any) error {
	return s.publish(ctx, userEventStream(userID), eventType, payload)
}

func (s *Store) PublishGlobalEvent(ctx context.Context, eventType string, payload any) error {
	return s.publish(ctx, globalEventStream(), eventType, payload)
}

func (s *Store) ReadEvents(
	ctx context.Context,
	userID, lastID string,
	block time.Duration,
) ([]Event, error) {
	if lastID == "" {
		lastID = "$"
	}
	streams, err := s.client.XRead(ctx, &redis.XReadArgs{
		Streams: []string{userEventStream(userID), globalEventStream(), lastID, lastID},
		Block:   block,
		Count:   100,
	}).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	events := make([]Event, 0)
	for _, stream := range streams {
		for _, message := range stream.Messages {
			eventType, _ := message.Values["type"].(string)
			data, _ := message.Values["data"].(string)
			events = append(events, Event{ID: message.ID, Type: eventType, Data: data})
		}
	}
	return events, nil
}

func (s *Store) SetGatewayResourceRoute(ctx context.Context, resourceType, resourceID, bindingID string, ttl time.Duration) error {
	return s.client.Set(ctx, gatewayResourceRouteKey(resourceType, resourceID), bindingID, ttl).Err()
}

func (s *Store) GetGatewayResourceRoute(ctx context.Context, resourceType, resourceID string) (string, error) {
	value, err := s.client.Get(ctx, gatewayResourceRouteKey(resourceType, resourceID)).Result()
	if errors.Is(err, redis.Nil) {
		return "", ErrSessionMissing
	}
	return value, err
}

func (s *Store) publish(ctx context.Context, stream, eventType string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode event payload: %w", err)
	}
	return s.client.XAdd(ctx, &redis.XAddArgs{
		Stream: stream,
		MaxLen: s.streamMaxLength,
		Approx: true,
		Values: map[string]any{"type": eventType, "data": string(data)},
	}).Err()
}

func verificationKey(email, purpose string) string {
	return "auth:verification:" + purpose + ":" + email
}

func verificationCooldownKey(email, purpose string) string {
	return "auth:verification:cooldown:" + purpose + ":" + email
}

func refreshKey(hash string) string {
	return "auth:refresh:" + hash
}

func loginChallengeKey(hash string) string {
	return "auth:login-challenge:" + hash
}

func usedRefreshKey(hash string) string {
	return "auth:refresh:used:" + hash
}

func revokedFamilyKey(familyID string) string {
	return "auth:refresh:family:revoked:" + familyID
}

func invitationKey(hash string) string {
	return "auth:teacher-invitation:" + hash
}

func userEventStream(userID string) string {
	return "events:user:" + userID
}

func globalEventStream() string {
	return "events:global"
}

func gatewayResourceRouteKey(resourceType, resourceID string) string {
	return "gateway:resource-route:" + resourceType + ":" + resourceID
}

func HashKey(hash []byte) string {
	return base64.RawURLEncoding.EncodeToString(hash)
}

func StringValue(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case int64:
		return strconv.FormatInt(value, 10)
	default:
		return fmt.Sprint(value)
	}
}
