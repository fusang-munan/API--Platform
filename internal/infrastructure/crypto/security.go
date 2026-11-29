package crypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

type AccessClaims struct {
	Role        string `json:"role"`
	FamilyID    string `json:"sid,omitempty"`
	AuthVersion int64  `json:"av,omitempty"`
	jwt.RegisteredClaims
}

const legacyAccessMaxAge = 5 * time.Minute

func (c AccessClaims) ValidUntil() time.Time {
	expires := c.ExpiresAt.Time
	if c.FamilyID == "" && c.IssuedAt != nil {
		if cutoff := c.IssuedAt.Add(legacyAccessMaxAge); cutoff.Before(expires) {
			return cutoff
		}
	}
	return expires
}

type Manager struct {
	jwtKey              []byte
	authPepper          []byte
	apiKeyPepper        []byte
	otherAPIKeyPepper   []byte
	credentialAEAD      cipher.AEAD
	otherCredentialAEAD cipher.AEAD
	accessTTL           time.Duration
	now                 func() time.Time
}

func NewManager(jwtKey, authPepper, apiKeyPepper, encryptionKey []byte, accessTTL time.Duration) (*Manager, error) {
	if len(encryptionKey) != 32 {
		return nil, fmt.Errorf("credential encryption requires a 32-byte key")
	}
	return NewRuntimeManager(jwtKey, authPepper, apiKeyPepper, encryptionKey, accessTTL, KeyRotation{})
}

type KeyRotation struct {
	NextAPIKeyPepper   []byte
	NextEncryptionKey  []byte
	WriteNextAPIKey    bool
	WriteNextEncrypted bool
}

// NewRuntimeManager accepts absent scoped keys so other features can continue.
// NEXT is always accepted for reads. It becomes the writer only alongside a valid current key.
func NewRuntimeManager(jwtKey, authPepper, apiKeyPepper, encryptionKey []byte, accessTTL time.Duration, rotation KeyRotation) (*Manager, error) {
	aead, err := credentialCipher(encryptionKey)
	if err != nil {
		return nil, err
	}
	otherAEAD, err := credentialCipher(rotation.NextEncryptionKey)
	if err != nil {
		return nil, err
	}
	if rotation.WriteNextEncrypted && aead != nil && otherAEAD != nil {
		aead, otherAEAD = otherAEAD, aead
	}
	otherPepper := rotation.NextAPIKeyPepper
	if rotation.WriteNextAPIKey && len(apiKeyPepper) != 0 && len(otherPepper) != 0 {
		apiKeyPepper, otherPepper = otherPepper, apiKeyPepper
	}
	if bytes.Equal(apiKeyPepper, otherPepper) {
		otherPepper = nil
	}
	if bytes.Equal(encryptionKey, rotation.NextEncryptionKey) {
		otherAEAD = nil
	}
	return &Manager{
		jwtKey:              append([]byte(nil), jwtKey...),
		authPepper:          append([]byte(nil), authPepper...),
		apiKeyPepper:        append([]byte(nil), apiKeyPepper...),
		otherAPIKeyPepper:   append([]byte(nil), otherPepper...),
		credentialAEAD:      aead,
		otherCredentialAEAD: otherAEAD,
		accessTTL:           accessTTL,
		now:                 time.Now,
	}, nil
}

func credentialCipher(key []byte) (cipher.AEAD, error) {
	if len(key) == 0 {
		return nil, nil
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("credential encryption requires a 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

const (
	passwordMinLength = 8
	passwordMaxLength = 128
)

func ValidatePassword(password string) error {
	if len(password) < passwordMinLength {
		return fmt.Errorf("password must be at least 8 characters and include letters and numbers")
	}
	if len(password) > passwordMaxLength {
		return fmt.Errorf("password must be at most 128 characters")
	}
	var hasLetter, hasDigit bool
	for i := 0; i < len(password); i++ {
		r := password[i]
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
			hasLetter = true
		case r >= '0' && r <= '9':
			hasDigit = true
		}
	}
	if !hasLetter || !hasDigit {
		return fmt.Errorf("password must be at least 8 characters and include letters and numbers")
	}
	return nil
}

func HashPassword(password string) (string, error) {
	if err := ValidatePassword(password); err != nil {
		return "", err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(hash), nil
}

func VerifyPassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func (m *Manager) IssueAccessToken(userID uuid.UUID, role string) (string, time.Time, error) {
	return m.IssueSessionAccessToken(userID, role, "", 0)
}

func (m *Manager) IssueSessionAccessToken(userID uuid.UUID, role, familyID string, authVersion int64) (string, time.Time, error) {
	if len(m.jwtKey) == 0 {
		return "", time.Time{}, fmt.Errorf("access token signing is unavailable")
	}
	now := m.now().UTC()
	expiresAt := now.Add(m.accessTTL)
	claims := AccessClaims{
		Role: role, FamilyID: familyID, AuthVersion: authVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    "nebula",
			Subject:   userID.String(),
			Audience:  jwt.ClaimStrings{"nebula-control"},
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			ID:        uuid.Must(uuid.NewV7()).String(),
		},
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(m.jwtKey)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign access token: %w", err)
	}
	return token, expiresAt, nil
}

func (m *Manager) ParseAccessToken(raw string) (AccessClaims, error) {
	if len(m.jwtKey) == 0 {
		return AccessClaims{}, fmt.Errorf("access token verification is unavailable")
	}
	var claims AccessClaims
	token, err := jwt.ParseWithClaims(raw, &claims, func(token *jwt.Token) (any, error) {
		if token.Method != jwt.SigningMethodHS256 {
			return nil, fmt.Errorf("unexpected JWT signing method")
		}
		return m.jwtKey, nil
	},
		jwt.WithAudience("nebula-control"),
		jwt.WithIssuer("nebula"),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(m.now),
	)
	if err != nil || !token.Valid || claims.IssuedAt == nil || !m.now().Before(claims.ValidUntil()) {
		return AccessClaims{}, fmt.Errorf("invalid access token")
	}
	if _, err := uuid.Parse(claims.Subject); err != nil {
		return AccessClaims{}, fmt.Errorf("invalid access token subject")
	}
	return claims, nil
}

func (m *Manager) NewOpaqueToken(prefix string, bytes int) (string, error) {
	raw := make([]byte, bytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

func (m *Manager) AccessTokensConfigured() bool {
	return len(m.jwtKey) != 0
}

func (m *Manager) AuthConfigured() bool {
	return m.AccessTokensConfigured() && len(m.authPepper) != 0
}

func (m *Manager) HashAuthState(value string) []byte {
	if len(m.authPepper) == 0 {
		return nil
	}
	return hmacSHA256(m.authPepper, value)
}

func (m *Manager) HashAPIKey(value string) []byte {
	if len(m.apiKeyPepper) == 0 {
		return nil
	}
	return hmacSHA256(m.apiKeyPepper, value)
}

func (m *Manager) APIKeyHashes(value string) [][]byte {
	var hashes [][]byte
	if primary := m.HashAPIKey(value); primary != nil {
		hashes = append(hashes, primary)
	}
	if len(m.otherAPIKeyPepper) != 0 {
		hashes = append(hashes, hmacSHA256(m.otherAPIKeyPepper, value))
	}
	return hashes
}

func (m *Manager) MatchesAPIKeyHash(value string, stored []byte) bool {
	for _, hash := range m.APIKeyHashes(value) {
		if hmac.Equal(hash, stored) {
			return true
		}
	}
	return false
}

func (m *Manager) NewAPIKey() (secret, prefix string, hash []byte, err error) {
	if len(m.apiKeyPepper) == 0 {
		return "", "", nil, fmt.Errorf("API key generation is unavailable")
	}
	secret, err = m.NewOpaqueToken("neb_sk_", 32)
	if err != nil {
		return "", "", nil, err
	}
	prefixLength := 16
	if len(secret) < prefixLength {
		prefixLength = len(secret)
	}
	return secret, secret[:prefixLength], m.HashAPIKey(secret), nil
}

func (m *Manager) EncryptCredential(plaintext string) ([]byte, error) {
	if strings.TrimSpace(plaintext) == "" {
		return nil, fmt.Errorf("credential is required")
	}
	return m.encryptWithAAD(plaintext, "nebula-provider-v1")
}

func (m *Manager) DecryptCredential(ciphertext []byte) (string, error) {
	return m.decryptWithAAD(ciphertext, "nebula-provider-v1")
}

func (m *Manager) EncryptAPIKey(plaintext string) ([]byte, error) {
	if strings.TrimSpace(plaintext) == "" {
		return nil, fmt.Errorf("API key is required")
	}
	return m.encryptWithAAD(plaintext, "nebula-api-key-v1")
}

func (m *Manager) DecryptAPIKey(ciphertext []byte) (string, error) {
	return m.decryptWithAAD(ciphertext, "nebula-api-key-v1")
}

func (m *Manager) encryptWithAAD(plaintext, aad string) ([]byte, error) {
	if m.credentialAEAD == nil {
		return nil, fmt.Errorf("credential encryption is unavailable")
	}
	nonce := make([]byte, m.credentialAEAD.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate encryption nonce: %w", err)
	}
	return m.credentialAEAD.Seal(nonce, nonce, []byte(plaintext), []byte(aad)), nil
}

func (m *Manager) decryptWithAAD(ciphertext []byte, aad string) (string, error) {
	for _, aead := range []cipher.AEAD{m.credentialAEAD, m.otherCredentialAEAD} {
		if aead == nil || len(ciphertext) < aead.NonceSize()+aead.Overhead() {
			continue
		}
		nonceSize := aead.NonceSize()
		plaintext, err := aead.Open(nil, ciphertext[:nonceSize], ciphertext[nonceSize:], []byte(aad))
		if err == nil {
			return string(plaintext), nil
		}
	}
	return "", fmt.Errorf("credential could not be decrypted with the configured keys")
}

func hmacSHA256(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return mac.Sum(nil)
}
