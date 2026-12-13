// Command seed populates an imported, disposable Home database before startup.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPIHome/internal/cluster"
	log "github.com/sirupsen/logrus"
)

func main() {
	if err := seed(); err != nil {
		log.Error(err)
		os.Exit(1)
	}
}

func seed() error {
	ctx := context.Background()
	if len(os.Args) != 2 || !filepath.IsAbs(os.Args[1]) || filepath.Base(os.Args[1]) != "home.db" ||
		!strings.HasPrefix(filepath.Base(filepath.Dir(os.Args[1])), "home-lab-") {
		return fmt.Errorf("run the lab through run.py with an isolated database")
	}
	if _, errStat := os.Stat(os.Args[1]); errStat != nil {
		return errStat
	}
	db, err := cluster.OpenSQLite(ctx, os.Args[1])
	if err != nil {
		return err
	}
	repo := cluster.NewRepository(db)
	now := time.Now().UTC()
	for i, name := range []string{"研发助手", "Build bot", ""} {
		key := rand.Text()
		_, errCreate := repo.CreateAPIKey(ctx, cluster.APIKeyEntryUpdate{
			APIKey: key, DisplayName: &name, DisplayNameSet: true,
		})
		if errCreate != nil {
			return errCreate
		}
		for j := 0; j < 3-i; j++ {
			payload, errMarshal := json.Marshal(map[string]any{
				"timestamp":  now.Add(-time.Duration(3*j+i+1) * time.Minute),
				"request_id": fmt.Sprintf("lab-%d-%d", i, j), "api_key": key,
				"provider": "openai-compatible-fixture", "model": "fixture-model",
				"endpoint": "/v1/chat/completions", "latency_ms": 800 + i*100,
				"tokens": map[string]int{"input_tokens": 200, "output_tokens": 80, "total_tokens": 280},
			})
			if errMarshal != nil {
				return errMarshal
			}
			if _, errAppend := repo.AppendUsage(ctx, string(payload), "127.0.0.1"); errAppend != nil {
				return errAppend
			}
		}
	}
	return nil
}
