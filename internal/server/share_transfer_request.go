package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

type shareTransferRequest struct {
	Link               string `json:"link" form:"link"`
	SavePath           string `json:"save_path" form:"save_path"`
	Key                string `json:"key" form:"key"`
	SubscriptionID     uint   `json:"subscription_id" form:"subscription_id"`
	TMDBID             int    `json:"tmdb_id" form:"tmdb_id"`
	MediaType          string `json:"media_type" form:"media_type"`
	SeasonNumber       *int   `json:"season_number" form:"season_number"`
	MediaRequestID     uint   `json:"media_request_id" form:"media_request_id"`
	CanonicalTitle     string `json:"canonical_title" form:"canonical_title"`
	OriginalTitle      string `json:"original_title" form:"original_title"`
	Year               int    `json:"year" form:"year"`
	StartEpisodeNumber int    `json:"start_episode_number" form:"start_episode_number"`
	TotalEpisodeCount  int    `json:"total_episode_count" form:"total_episode_count"`
	Origin             string `json:"origin" form:"origin"`
	CorrelationID      string `json:"correlation_id" form:"correlation_id"`
	OverwriteExisting  bool   `json:"overwrite_existing" form:"overwrite_existing"`
}

func readShareTransferRequest(c *gin.Context) (shareTransferRequest, error) {
	req := shareTransferRequestFromValues(c.Query)
	if req.Key == "" {
		req.Key = strings.TrimSpace(c.GetHeader("X-Hexgate-Share-Key"))
	}
	if req.Key == "" {
		if auth := strings.TrimSpace(c.GetHeader("Authorization")); len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
			req.Key = strings.TrimSpace(auth[7:])
		}
	}

	if c.Request.Method == http.MethodPost {
		if strings.Contains(strings.ToLower(c.GetHeader("Content-Type")), "application/json") {
			var body shareTransferRequest
			if err := c.ShouldBindJSON(&body); err != nil && !errors.Is(err, io.EOF) {
				return req, fmt.Errorf("JSON 请求体格式错误: %w", err)
			} else if err == nil {
				mergeShareTransferRequest(&req, body)
			}
		} else if err := c.Request.ParseForm(); err != nil {
			return req, fmt.Errorf("表单请求体解析失败: %w", err)
		} else {
			mergeShareTransferRequest(&req, shareTransferRequestFromValues(c.Request.Form.Get))
		}
	}

	req.MediaType = strings.ToLower(strings.TrimSpace(req.MediaType))
	if req.Origin == "" {
		req.Origin = "external_api"
	}
	if req.Link == "" {
		return req, fmt.Errorf("缺少分享链接")
	}
	return req, nil
}

func shareTransferRequestFromValues(value func(string) string) shareTransferRequest {
	season, hasSeason := parseOptionalShareTransferInt(value("season_number"))
	req := shareTransferRequest{
		Link:               strings.TrimSpace(value("link")),
		SavePath:           strings.TrimSpace(value("save_path")),
		Key:                strings.TrimSpace(value("key")),
		TMDBID:             parseShareTransferInt(value("tmdb_id")),
		MediaType:          strings.TrimSpace(value("media_type")),
		MediaRequestID:     parseShareTransferUint(value("media_request_id")),
		CanonicalTitle:     strings.TrimSpace(value("canonical_title")),
		OriginalTitle:      strings.TrimSpace(value("original_title")),
		Year:               parseShareTransferInt(value("year")),
		StartEpisodeNumber: parseShareTransferInt(value("start_episode_number")),
		TotalEpisodeCount:  parseShareTransferInt(value("total_episode_count")),
		Origin:             strings.TrimSpace(value("origin")),
		CorrelationID:      strings.TrimSpace(value("correlation_id")),
	}
	if hasSeason {
		req.SeasonNumber = &season
	}
	return req
}

func parseShareTransferInt(value string) int {
	parsed, _ := strconv.Atoi(strings.TrimSpace(value))
	return parsed
}

func parseShareTransferUint(value string) uint {
	parsed, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return 0
	}
	return uint(parsed)
}

func parseOptionalShareTransferInt(value string) (int, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	parsed, err := strconv.Atoi(value)
	return parsed, err == nil
}

func mergeShareTransferRequest(dst *shareTransferRequest, src shareTransferRequest) {
	if dst == nil {
		return
	}
	if dst.Link == "" {
		dst.Link = strings.TrimSpace(src.Link)
	}
	if dst.SavePath == "" {
		dst.SavePath = strings.TrimSpace(src.SavePath)
	}
	if dst.Key == "" {
		dst.Key = strings.TrimSpace(src.Key)
	}
	if dst.TMDBID == 0 {
		dst.TMDBID = src.TMDBID
	}
	if dst.MediaType == "" {
		dst.MediaType = strings.TrimSpace(src.MediaType)
	}
	if dst.SeasonNumber == nil {
		dst.SeasonNumber = src.SeasonNumber
	}
	if dst.MediaRequestID == 0 {
		dst.MediaRequestID = src.MediaRequestID
	}
	if dst.CanonicalTitle == "" {
		dst.CanonicalTitle = strings.TrimSpace(src.CanonicalTitle)
	}
	if dst.OriginalTitle == "" {
		dst.OriginalTitle = strings.TrimSpace(src.OriginalTitle)
	}
	if dst.Year == 0 {
		dst.Year = src.Year
	}
	if dst.StartEpisodeNumber == 0 {
		dst.StartEpisodeNumber = src.StartEpisodeNumber
	}
	if dst.TotalEpisodeCount == 0 {
		dst.TotalEpisodeCount = src.TotalEpisodeCount
	}
	if dst.Origin == "" {
		dst.Origin = strings.TrimSpace(src.Origin)
	}
	if dst.SubscriptionID == 0 {
		dst.SubscriptionID = src.SubscriptionID
	}
	if dst.CorrelationID == "" {
		dst.CorrelationID = strings.TrimSpace(src.CorrelationID)
	}
	if !dst.OverwriteExisting && src.OverwriteExisting {
		dst.OverwriteExisting = true
	}
}
