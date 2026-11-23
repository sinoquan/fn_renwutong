package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Keyring 保存设备本地主密钥。密钥与设备信息无关：
// 设备变化不影响解密；密钥文件丢失则数据不可解（可告知、可预防的运维风险）。
type Keyring struct {
	key    []byte
	dir    string
	loaded bool
}

const keyFileName = "keyring"
const keyVersion = 1

// LoadOrCreate 读取或首次生成主密钥。目录 0700、文件 0600。
func LoadOrCreate(dir string) (*Keyring, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, keyFileName)
	b, err := os.ReadFile(path)
	if err == nil {
		raw := strings.TrimSpace(string(b))
		key, derr := base64.StdEncoding.DecodeString(raw)
		if derr != nil || len(key) != 32 {
			return nil, errors.New("密钥文件损坏：长度或编码不正确")
		}
		return &Keyring{key: key, dir: dir, loaded: true}, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(key)), 0o600); err != nil {
		return nil, err
	}
	return &Keyring{key: key, dir: dir, loaded: true}, nil
}

// Fingerprint 主密钥层派生的指纹，用于备份/还原预检。
func (k *Keyring) Fingerprint() string {
	mac := hmac.New(sha256.New, k.key)
	mac.Write([]byte("renwutong/id-fingerprint"))
	return fmt.Sprintf("%x", mac.Sum(nil))[:32]
}

// Encrypt 字段级加密。AAD 绑定 key_version / task / field，防止密文搬运。
func (k *Keyring) Encrypt(taskID int64, field, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	block, err := aes.NewCipher(k.key)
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
	aad := []byte(fmt.Sprintf("v%d|%d|%s", keyVersion, taskID, field))
	ct := gcm.Seal(nil, nonce, []byte(plain), aad)
	out := append(nonce, ct...)
	return base64.StdEncoding.EncodeToString(out), nil
}

// Decrypt 解密字段。失败返回 ErrUnreadable，调用方必须转成“凭据不可解”，不得当作未登录。
var ErrUnreadable = errors.New("凭据不可解")

func (k *Keyring) Decrypt(taskID int64, field, enc string) (string, error) {
	if enc == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", ErrUnreadable
	}
	block, err := aes.NewCipher(k.key)
	if err != nil {
		return "", ErrUnreadable
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(raw) < gcm.NonceSize() {
		return "", ErrUnreadable
	}
	nonce, ct := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	aad := []byte(fmt.Sprintf("v%d|%d|%s", keyVersion, taskID, field))
	plain, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return "", ErrUnreadable
	}
	return string(plain), nil
}
