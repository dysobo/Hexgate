package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/hexpool"
	"github.com/Qoo-330ml/Hexgate/pkg/hexpoolproto"
)

func TestSearchHexPoolByTMDBIDWithoutTitleFilterAndFallbackToTitle(t *testing.T) {
	var (
		mu    sync.Mutex
		items []hexpoolproto.ResourceMetadata
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/hexpool/v1/resources/batch-upsert":
			var req hexpoolproto.BatchUpsertRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			items = append(items, req.Items...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(hexpoolproto.BatchUpsertResponse{Upserted: len(req.Items)})

		case r.Method == http.MethodGet && r.URL.Path == "/hexpool/v1/resources":
			q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
			mediaType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("media_type")))
			tmdbID, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("tmdb_id")))

			mu.Lock()
			var matched []hexpoolproto.ResourceItem
			for _, it := range items {
				if mediaType != "" && strings.ToLower(it.MediaType) != mediaType {
					continue
				}
				if tmdbID > 0 && it.TMDBID != tmdbID {
					continue
				}
				if q != "" {
					if !strings.Contains(strings.ToLower(it.FileName), q) &&
						!strings.Contains(strings.ToLower(it.TMDBTitle), q) &&
						!strings.Contains(strings.ToLower(it.SHA1), q) {
						continue
					}
				}
				matched = append(matched, hexpoolproto.ResourceItem{
					SHA1:               it.SHA1,
					FileSize:           it.FileSize,
					FileName:           it.FileName,
					MediaType:          it.MediaType,
					TMDBID:             it.TMDBID,
					TMDBTitle:          it.TMDBTitle,
					OnlineHoldersCount: 1,
					TotalHoldersCount:  1,
					UpdatedAt:          time.Now().Unix(),
				})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(hexpoolproto.ResourceListResponse{
				Items:    matched,
				Total:    int64(len(matched)),
				Page:     1,
				PageSize: 20,
			})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	// Publish:
	// 1. Movie with exact TMDBID=438631, English filename, and empty TMDBTitle (no Chinese text at all).
	// 2. Unscraped TV file with TMDBID=0 and Chinese filename.
	gwHolder := hexpool.NewGatewayClient(ts.URL, "holder-tok", ts.Client())
	_, err := gwHolder.BatchUpsert(context.Background(), []hexpoolproto.ResourceMetadata{
		{
			SHA1:      "1111111111111111111111111111111111111111",
			FileSize:  4 * 1024 * 1024 * 1024,
			FileName:  "Dune.2021.2160p.WEB-DL.H265.mkv",
			MediaType: "movie",
			TMDBID:    438631,
			TMDBTitle: "",
		},
		{
			SHA1:      "2222222222222222222222222222222222222222",
			FileSize:  2 * 1024 * 1024 * 1024,
			FileName:  "三体.S01E01.2160p.WEB-DL.mkv",
			MediaType: "tv",
			TMDBID:    0,
		},
	})
	if err != nil {
		t.Fatalf("batch upsert: %v", err)
	}

	gwReq := hexpool.NewGatewayClient(ts.URL, "requester-tok", ts.Client())

	// Case 1: Search with TMDBID=438631 and Chinese title "沙丘" -> MUST match English filename via TMDBID.
	items1, err := searchHexPoolWithClient(context.Background(), gwReq, 438631, "movie", "沙丘")
	if err != nil {
		t.Fatalf("search by tmdb_id failed: %v", err)
	}
	if len(items1) != 1 || items1[0].SHA1 != "1111111111111111111111111111111111111111" {
		t.Fatalf("expected English file matched via tmdb_id without Chinese title AND-exclusion, got %+v", items1)
	}

	// Case 2: Search with unindexed TMDBID=999999 and title "三体" -> falls back to title search and finds unscraped file.
	items2, err := searchHexPoolWithClient(context.Background(), gwReq, 999999, "tv", "三体")
	if err != nil {
		t.Fatalf("search fallback by title failed: %v", err)
	}
	if len(items2) != 1 || items2[0].SHA1 != "2222222222222222222222222222222222222222" {
		t.Fatalf("expected title fallback to find unscraped file, got %+v", items2)
	}
}
