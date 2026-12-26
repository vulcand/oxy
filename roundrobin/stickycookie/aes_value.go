package stickycookie

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vulcand/oxy/v2/internal/holsterv4/clock"
)

// AESValue manages hashed sticky value.
type AESValue struct {
	block cipher.AEAD
	ttl   time.Duration
}

// NewAESValue takes a fixed-size key and returns an CookieValue or an error.
// Key size must be exactly one of 16, 24, or 32 bytes to select AES-128, AES-192, or AES-256.
func NewAESValue(key []byte, ttl time.Duration) (*AESValue, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	return &AESValue{block: gcm, ttl: ttl}, nil
}

// Get hashes the sticky value.
func (v *AESValue) Get(raw *url.URL) string {
	base := raw.String()
	if v.ttl > 0 {
		base = fmt.Sprintf("%s|%d", base, clock.Now().UTC().Add(v.ttl).Unix())
	}

	nonce := make([]byte, v.block.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		// This is a near-impossible error condition on modern systems:
		// crypto/rand failing to return the requested bytes.
		panic(err)
	}

	obfuscated := v.block.Seal(nil, nonce, []byte(base), nil)
	// We append the 12byte nonce onto the end of the message
	obfuscated = append(obfuscated, nonce...)
	obfuscatedStr := base64.RawURLEncoding.EncodeToString(obfuscated)

	return obfuscatedStr
}

// FindURL gets url from array that match the value.
func (v *AESValue) FindURL(raw string, urls []*url.URL) (*url.URL, error) {
	rawURL, err := v.fromValue(raw)
	if err != nil {
		return nil, err
	}

	for _, u := range urls {
		ok, err := areURLEqual(rawURL, u)
		if err != nil {
			return nil, err
		}

		if ok {
			return u, nil
		}
	}

	return nil, nil
}

func (v *AESValue) fromValue(obfuscatedStr string) (string, error) {
	obfuscated, err := base64.RawURLEncoding.DecodeString(obfuscatedStr)
	if err != nil {
		return "", err
	}

	// The first len-12 bytes is the ciphertext, the last 12 bytes is the nonce
	n := len(obfuscated) - 12
	if n <= 0 {
		// Protect against range errors causing panics
		return "", errors.New("post-base64-decoded string is too short")
	}

	nonce := obfuscated[n:]
	obfuscated = obfuscated[:n]

	raw, err := v.block.Open(nil, nonce, obfuscated, nil)
	if err != nil {
		return "", err
	}

	if v.ttl > 0 {
		rawParts := strings.Split(string(raw), "|")
		if len(rawParts) < 2 {
			return "", fmt.Errorf("TTL set but cookie doesn't contain an expiration: '%s'", raw)
		}

		// validate the ttl
		i, err := strconv.ParseInt(rawParts[1], 10, 64)
		if err != nil {
			return "", err
		}

		if clock.Now().UTC().After(clock.Unix(i, 0).UTC()) {
			strTime := clock.Unix(i, 0).UTC().String()
			return "", fmt.Errorf("TTL expired: '%s' (%s)", raw, strTime)
		}

		raw = []byte(rawParts[0])
	}

	return string(raw), nil
}
