package crypto

import (
	"bytes"
	"testing"
	"time"
)

func TestRotateCredentialAndKeyPepperInTwoPhases(t *testing.T) {
	oldPepper := bytes.Repeat([]byte{1}, 32)
	nextPepper := bytes.Repeat([]byte{2}, 32)
	oldKey := bytes.Repeat([]byte{3}, 32)
	nextKey := bytes.Repeat([]byte{4}, 32)
	old, err := NewManager(nil, nil, oldPepper, oldKey, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	next, err := NewManager(nil, nil, nextPepper, nextKey, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	oldCredential, _ := old.EncryptCredential("old provider")
	oldStudentKey, _ := old.EncryptAPIKey("old student")
	nextCredential, _ := next.EncryptCredential("next provider")
	nextStudentKey, _ := next.EncryptAPIKey("next student")
	oldHash := old.HashAPIKey("old student")
	nextHash := next.HashAPIKey("next student")
	for _, writeNext := range []bool{false, true} {
		dual, err := NewRuntimeManager(nil, nil, oldPepper, oldKey, time.Minute, KeyRotation{
			NextAPIKeyPepper: nextPepper, NextEncryptionKey: nextKey,
			WriteNextAPIKey: writeNext, WriteNextEncrypted: writeNext,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			read func([]byte) (string, error)
			raw  []byte
			want string
		}{
			{dual.DecryptCredential, oldCredential, "old provider"},
			{dual.DecryptCredential, nextCredential, "next provider"},
			{dual.DecryptAPIKey, oldStudentKey, "old student"},
			{dual.DecryptAPIKey, nextStudentKey, "next student"},
		} {
			if v, err := tc.read(tc.raw); err != nil || v != tc.want {
				t.Fatalf("dual decryption failed for writeNext=%t: %v", writeNext, err)
			}
		}
		if _, err := dual.DecryptCredential(oldStudentKey); err == nil {
			t.Fatal("student ciphertext was accepted as a provider credential")
		}
		if !dual.MatchesAPIKeyHash("old student", oldHash) || !dual.MatchesAPIKeyHash("next student", nextHash) ||
			dual.MatchesAPIKeyHash("wrong key", oldHash) {
			t.Fatal("dual API key lookup does not preserve existing keys")
		}
		writer := old
		if writeNext {
			writer = next
		}
		raw, _, hash, err := dual.NewAPIKey()
		if err != nil || !bytes.Equal(hash, writer.HashAPIKey(raw)) {
			t.Fatalf("wrong API Key writer: %v", err)
		}
		ciphertext, err := dual.EncryptCredential("new write")
		if err != nil {
			t.Fatal(err)
		}
		if value, err := writer.DecryptCredential(ciphertext); err != nil || value != "new write" {
			t.Fatalf("wrong credential writer: %v", err)
		}
	}
}

func TestRotationWithMissingKeyKeepsUsableReaders(t *testing.T) {
	key := bytes.Repeat([]byte{3}, 32)
	pepper := bytes.Repeat([]byte{2}, 32)
	currentOnly, err := NewRuntimeManager(nil, nil, pepper, key, time.Minute,
		KeyRotation{WriteNextAPIKey: true, WriteNextEncrypted: true})
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := currentOnly.EncryptCredential("current value")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := currentOnly.DecryptCredential(ciphertext); err != nil || v != "current value" {
		t.Fatalf("missing staged key disturbed the current writer: %v", err)
	}
	nextOnly, err := NewRuntimeManager(nil, nil, nil, nil, time.Minute,
		KeyRotation{NextAPIKeyPepper: pepper, NextEncryptionKey: key, WriteNextAPIKey: true, WriteNextEncrypted: true})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := nextOnly.DecryptCredential(ciphertext); err != nil || v != "current value" ||
		!nextOnly.MatchesAPIKeyHash("fixture", currentOnly.HashAPIKey("fixture")) {
		t.Fatalf("available key did not retain read access: %v", err)
	}
	if _, err := nextOnly.EncryptCredential("must not write"); err == nil {
		t.Fatal("promoted staged encryption key without its current key")
	}
	if _, _, _, err := nextOnly.NewAPIKey(); err == nil {
		t.Fatal("promoted staged pepper without its current pepper")
	}
}
