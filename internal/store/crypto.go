package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	encPrefix            = "enc:v1:"
	defaultSecretKeyFile = "/run/secrets/tsg_master_key"

	argonTime    = 1
	argonMemory  = 64 * 1024 // 64 MiB
	argonThreads = 4
	argonKeyLen  = 32 // AES-256
	saltLen      = 16
)

// loadMasterKey nạp khóa chủ theo thứ tự: Docker Secret -> TSG_MASTER_KEY -> .master.key cục bộ
func loadMasterKey(stateDir string) (string, error) {
	secretFile := strings.TrimSpace(os.Getenv("TSG_MASTER_KEY_FILE"))
	if secretFile == "" {
		secretFile = defaultSecretKeyFile
	}
	if raw, err := os.ReadFile(secretFile); err == nil {
		if key := strings.TrimSpace(string(raw)); key != "" {
			return key, nil
		}
	}

	if envKey := strings.TrimSpace(os.Getenv("TSG_MASTER_KEY")); envKey != "" {
		return envKey, nil
	}

	keyPath := filepath.Join(stateDir, ".master.key")
	if raw, err := os.ReadFile(keyPath); err == nil {
		if key := strings.TrimSpace(string(raw)); key != "" {
			log.Printf("[Store] CẢNH BÁO: Đang dùng khóa cục bộ %s. Khuyến nghị đặt TSG_MASTER_KEY hoặc Docker Secret.", keyPath)
			return key, nil
		}
	}

	// Tự sinh khóa ngẫu nhiên 32 byte và ghi nguyên tử bằng os.Link để tránh race giữa 2 node HA
	buf := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("không thể sinh khóa ngẫu nhiên: %w", err)
	}
	genKey := hex.EncodeToString(buf)

	tmp, err := os.CreateTemp(stateDir, ".master-key-*.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if _, err := tmp.WriteString(genKey); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}

	if err := os.Link(tmpName, keyPath); err != nil {
		_ = os.Remove(tmpName)
		if os.IsExist(err) {
			raw, readErr := os.ReadFile(keyPath)
			if readErr != nil {
				return "", readErr
			}
			return strings.TrimSpace(string(raw)), nil
		}
		return "", err
	}
	_ = os.Remove(tmpName)

	log.Printf("[Store] CẢNH BÁO: Đã tự sinh khóa tại %s. Khuyến nghị đặt TSG_MASTER_KEY hoặc Docker Secret cho môi trường production.", keyPath)
	return genKey, nil
}

// encryptString mã hóa chuỗi bằng Argon2id + AES-256-GCM: enc:v1:<salt>:<nonce>:<ciphertext>
func encryptString(masterKey, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}

	salt := make([]byte, saltLen)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return "", err
	}

	derivedKey := argon2.IDKey([]byte(masterKey), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	block, err := aes.NewCipher(derivedKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}

	ciphertext := gcm.Seal(nil, nonce, []byte(plaintext), nil)
	return fmt.Sprintf("%s%s:%s:%s",
		encPrefix,
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(nonce),
		base64.StdEncoding.EncodeToString(ciphertext),
	), nil
}

// decryptString giải mã chuỗi enc:v1:...; tương thích ngược nếu chuỗi cũ chưa mã hóa
func decryptString(masterKey, value string) (string, error) {
	if value == "" || !strings.HasPrefix(value, encPrefix) {
		return value, nil
	}

	parts := strings.Split(strings.TrimPrefix(value, encPrefix), ":")
	if len(parts) != 3 {
		return "", errors.New("định dạng dữ liệu mã hóa không hợp lệ")
	}

	salt, err := base64.StdEncoding.DecodeString(parts[0])
	if err != nil {
		return "", fmt.Errorf("lỗi giải mã salt: %w", err)
	}
	nonce, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("lỗi giải mã nonce: %w", err)
	}
	ciphertext, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return "", fmt.Errorf("lỗi giải mã ciphertext: %w", err)
	}

	derivedKey := argon2.IDKey([]byte(masterKey), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	block, err := aes.NewCipher(derivedKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(nonce) != gcm.NonceSize() {
		return "", errors.New("độ dài nonce không hợp lệ")
	}

	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", errors.New("giải mã thất bại (sai TSG_MASTER_KEY hoặc config.json đã bị sửa đổi)")
	}
	return string(plain), nil
}
