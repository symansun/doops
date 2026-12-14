package server

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// The primary key is the only key that encrypts. The previous key is a
// read-only window that lets a rotation finish without losing access to payloads
// that have not been rewritten yet. Both are derived exactly like the original
// single key, so no stored envelope changes shape.
const (
	secretKeyEnv         = "DOOPS_GATEWAY_SECRET_KEY"
	previousSecretKeyEnv = "DOOPS_GATEWAY_SECRET_KEY_PREVIOUS"

	secretEnvelopePrefixV1 = "v1:"
	secretEnvelopePrefixV2 = "v2:"
)

var (
	// ErrSecretKeyMismatch means DOOPS_GATEWAY_SECRET_KEY is not the key that
	// encrypted the stored credential payloads. Writes must stop: encrypting
	// with a different key still succeeds and silently mixes keys.
	ErrSecretKeyMismatch = errors.New("DOOPS_GATEWAY_SECRET_KEY does not match the stored credential payloads")
	// ErrSecretKeyConflict means DOOPS_GATEWAY_SECRET_KEY and
	// DOOPS_GATEWAY_SECRET_KEY_PREVIOUS hold the same value. A rotation window
	// whose two keys are equal would hide a lost key, so it is refused before a
	// single payload is touched.
	ErrSecretKeyConflict = errors.New("gateway_secret_key_conflict: DOOPS_GATEWAY_SECRET_KEY and DOOPS_GATEWAY_SECRET_KEY_PREVIOUS are the same key")
	// ErrCredentialCiphertextInvalid is returned for an envelope that cannot be
	// decoded or opened. It never carries AEAD text or key material.
	ErrCredentialCiphertextInvalid = errors.New("credential ciphertext could not be decrypted")
)

func encryptSecret(plaintext string) (string, error) {
	return encryptSecretEnvelope(plaintext, nil, secretEnvelopePrefixV1)
}

func decryptSecret(ciphertext string) (string, error) {
	return decryptSecretEnvelope(ciphertext, nil, secretEnvelopePrefixV1)
}

func encryptSecretWithAAD(plaintext string, aad []byte) (string, error) {
	return encryptSecretEnvelope(plaintext, aad, secretEnvelopePrefixV2)
}

func decryptSecretWithAAD(ciphertext string, aad []byte) (string, error) {
	return decryptSecretEnvelope(ciphertext, aad, secretEnvelopePrefixV2)
}

func encryptSecretEnvelope(plaintext string, aad []byte, prefix string) (string, error) {
	if strings.TrimSpace(prefix) == "" {
		return "", errors.New("credential envelope prefix is required")
	}
	gcm, err := secretGCM()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("%w: nonce", ErrCredentialCiphertextInvalid)
	}
	sealed := gcm.Seal(nil, nonce, []byte(plaintext), aad)
	return prefix + base64.RawStdEncoding.EncodeToString(append(nonce, sealed...)), nil
}

// decryptSecretEnvelope opens a stored envelope with the primary key and, while
// a rotation window is configured, with the previous key. The previous key
// never encrypts; it only keeps payloads readable until RotateStoreSecretKey
// rewrites them.
func decryptSecretEnvelope(ciphertext string, aad []byte, prefix string) (string, error) {
	raw, err := decodeSecretEnvelope(ciphertext, prefix)
	if err != nil || raw == nil {
		return "", err
	}
	ring, err := secretKeyRingFromEnv()
	if err != nil {
		return "", err
	}
	plain, primaryErr := openSecretEnvelopeRaw(ring.primary, raw, aad)
	if primaryErr == nil {
		return plain, nil
	}
	if ring.previous != nil {
		if plain, previousErr := openSecretEnvelopeRaw(ring.previous, raw, aad); previousErr == nil {
			return plain, nil
		}
	}
	return "", primaryErr
}

// decodeSecretEnvelope checks the prefix and decodes the base64 body. An empty
// stored value yields (nil, nil): callers keep treating it as "no payload".
func decodeSecretEnvelope(ciphertext, prefix string) ([]byte, error) {
	ciphertext = strings.TrimSpace(ciphertext)
	if ciphertext == "" {
		return nil, nil
	}
	if strings.TrimSpace(prefix) == "" {
		return nil, errors.New("credential envelope prefix is required")
	}
	if !strings.HasPrefix(ciphertext, prefix) {
		return nil, fmt.Errorf("%w: unexpected envelope prefix", ErrCredentialCiphertextInvalid)
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(ciphertext, prefix))
	if err != nil {
		return nil, fmt.Errorf("%w: malformed envelope", ErrCredentialCiphertextInvalid)
	}
	return raw, nil
}

// openSecretEnvelopeRaw opens one decoded envelope with exactly one key. It
// returns an error wrapping ErrCredentialCiphertextInvalid when the key is
// wrong, the AAD differs, or the envelope is truncated.
func openSecretEnvelopeRaw(key, raw, aad []byte) (string, error) {
	gcm, err := secretGCMFor(key)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", fmt.Errorf("%w: truncated envelope", ErrCredentialCiphertextInvalid)
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], aad)
	if err != nil {
		return "", ErrCredentialCiphertextInvalid
	}
	return string(plain), nil
}

// secretKeyRing is the primary key plus the optional previous key of a rotation
// window.
type secretKeyRing struct {
	primary  []byte
	previous []byte
}

func secretKeyRingFromEnv() (secretKeyRing, error) {
	primary, err := secretKeyFromEnv()
	if err != nil {
		return secretKeyRing{}, err
	}
	rawPrevious := strings.TrimSpace(os.Getenv(previousSecretKeyEnv))
	if rawPrevious == "" {
		return secretKeyRing{primary: primary}, nil
	}
	if rawPrevious == strings.TrimSpace(os.Getenv(secretKeyEnv)) {
		return secretKeyRing{}, ErrSecretKeyConflict
	}
	sum := sha256.Sum256([]byte(rawPrevious))
	return secretKeyRing{primary: primary, previous: sum[:]}, nil
}

func secretGCM() (cipher.AEAD, error) {
	key, err := secretKeyFromEnv()
	if err != nil {
		return nil, err
	}
	return secretGCMFor(key)
}

func secretGCMFor(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("%w: cipher", ErrCredentialCiphertextInvalid)
	}
	return cipher.NewGCM(block)
}

// secretKeyFromEnv derives the writer key from the environment on every call.
// The derivation has not changed: sha256 over the trimmed configured value.
func secretKeyFromEnv() ([]byte, error) {
	raw := strings.TrimSpace(os.Getenv(secretKeyEnv))
	if raw == "" {
		return nil, ErrSecretKeyUnavailable
	}
	sum := sha256.Sum256([]byte(raw))
	return sum[:], nil
}

func secretKeyMACFromEnv() (string, error) {
	key, err := secretKeyFromEnv()
	if err != nil {
		return "", err
	}
	return secretKeyMACValue(key), nil
}

func secretKeyMACValue(key []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("doops/gateway-secret-key-check/v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// GatewaySecretKeyState reports what VerifySecretKey established about the
// configured key and the stored payloads.
type GatewaySecretKeyState int

const (
	// GatewaySecretKeyReady means the key marker matches the writer key.
	GatewaySecretKeyReady GatewaySecretKeyState = iota
	// GatewaySecretKeyAbsent means no key is configured and no payload needs one.
	GatewaySecretKeyAbsent
	// GatewaySecretKeyRotationPending means the marker still names the previous
	// key: reads work through the window, but RotateStoreSecretKey has not finished.
	GatewaySecretKeyRotationPending
)

// secretKeyMarker is the stored secret key MAC marker.
type secretKeyMarker struct {
	present bool
	mac     string
}

func (m secretKeyMarker) matches(key []byte) bool {
	return m.present && key != nil && hmac.Equal([]byte(m.mac), []byte(secretKeyMACValue(key)))
}

// openSecretEnvelopeWithKey opens one stored envelope with exactly the given
// key, for callers that must know which key matched. The envelope prefix, not
// the caller, decides whether an AAD is bound: a v1 row predates AAD and must
// still prove the key without one.
func openSecretEnvelopeWithKey(key []byte, ciphertext string, aad []byte) (string, error) {
	prefix := secretEnvelopePrefixV2
	if hasSecretEnvelopePrefix(strings.TrimSpace(ciphertext), secretEnvelopePrefixV1) {
		prefix = secretEnvelopePrefixV1
		aad = nil
	}
	raw, err := decodeSecretEnvelope(ciphertext, prefix)
	if err != nil || raw == nil {
		return "", err
	}
	return openSecretEnvelopeRaw(key, raw, aad)
}

func discardSecret(plain string) {
	if plain == "" {
		return
	}
	buf := []byte(plain)
	for i := range buf {
		buf[i] = 0
	}
}
