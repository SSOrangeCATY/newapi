package model

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

// Imported Sub2API factors are rewrapped under the destination's CRYPTO_SECRET.
// The migration utility emits this versioned envelope. Native New API factors
// keep their existing representation. Never fall back to treating a malformed
// legacy envelope as a plaintext seed.
const importedTOTPPrefix = "ptcrys-totp-v1:"
const importedTOTPKeyContext = "ptcrys:legacy-twofa:v1:key"
const importedTOTPAccountContext = "ptcrys:legacy-twofa:v1:user:"

var errImportedTOTPUnavailable = errors.New("imported two-factor secret is unavailable")
var importedTOTPSeedPattern = regexp.MustCompile(`^[A-Z2-7]{16,104}$`)

func importedTOTPCipher() (cipher.AEAD, error) {
	if len(common.CryptoSecret) < 32 {
		return nil, errImportedTOTPUnavailable
	}
	key := hmac.New(sha256.New, []byte(common.CryptoSecret))
	_, _ = key.Write([]byte(importedTOTPKeyContext))
	block, err := aes.NewCipher(key.Sum(nil))
	if err != nil {
		return nil, errImportedTOTPUnavailable
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errImportedTOTPUnavailable
	}
	return gcm, nil
}

func importedTOTPAAD(userID int) []byte {
	return []byte(importedTOTPAccountContext + strconv.Itoa(userID))
}

func (t *TwoFA) secretForVerification() (string, error) {
	if !strings.HasPrefix(t.Secret, "ptcrys-totp-") {
		return t.Secret, nil
	}
	encoded, recognized := strings.CutPrefix(t.Secret, importedTOTPPrefix)
	if !recognized || t.UserId <= 0 || len(t.Secret) > 255 {
		return "", errImportedTOTPUnavailable
	}
	gcm, err := importedTOTPCipher()
	if err != nil {
		return "", err
	}
	blob, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(blob) <= gcm.NonceSize()+gcm.Overhead() {
		return "", errImportedTOTPUnavailable
	}
	plain, err := gcm.Open(nil, blob[:gcm.NonceSize()], blob[gcm.NonceSize():], importedTOTPAAD(t.UserId))
	if err != nil || !importedTOTPSeedPattern.Match(plain) {
		return "", errImportedTOTPUnavailable
	}
	return string(plain), nil
}
