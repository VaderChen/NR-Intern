package bootstrap

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	continuationKeyFilename = "provider-state.key"
	continuationKeyBytes    = 32
)

// loadContinuationKey 讀取安裝專屬的隨機金鑰，第一次使用時建立。
//
// 它只用來產生續接狀態的範圍識別碼，不是憑證；遺失時會重新建立，
// 代價只是既有對話的思考區塊不再回送一次。
func loadContinuationKey(dataDir string) ([]byte, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, nil
	}
	path := filepath.Join(dataDir, continuationKeyFilename)
	key, err := os.ReadFile(path)
	if err == nil && len(key) == continuationKeyBytes {
		return key, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read provider state key: %w", err)
	}
	key = make([]byte, continuationKeyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate provider state key: %w", err)
	}
	temporary, err := os.CreateTemp(dataDir, continuationKeyFilename+".tmp.*")
	if err != nil {
		return nil, fmt.Errorf("create provider state key: %w", err)
	}
	defer os.Remove(temporary.Name())
	// CreateTemp 建立的檔案權限即為 0600。
	_, err = temporary.Write(key)
	err = errors.Join(err, temporary.Sync(), temporary.Close())
	if err == nil {
		err = replaceConfigFile(temporary.Name(), path)
	}
	if err != nil {
		return nil, fmt.Errorf("write provider state key: %w", err)
	}
	return key, nil
}
