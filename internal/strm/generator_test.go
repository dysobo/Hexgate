package strm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type fakeStrmDriver struct {
	files          map[string][]vfs.File
	filesByPath    map[string]vfs.File
	listCalls      map[string]int
	listErrors     map[string]error
	downloadURL    string
	downloadTimes  []time.Time
	getByPathCalls int
}

func (f *fakeStrmDriver) GetFileByPath(ctx context.Context, path string) (*vfs.File, error) {
	f.getByPathCalls++
	if file, ok := f.filesByPath[path]; ok {
		return &file, nil
	}
	return nil, fmt.Errorf("unexpected GetFileByPath call: %s", path)
}

func (f *fakeStrmDriver) ListFiles(ctx context.Context, dirID string) ([]vfs.File, error) {
	if f.listCalls == nil {
		f.listCalls = make(map[string]int)
	}
	f.listCalls[dirID]++
	if err := f.listErrors[dirID]; err != nil {
		return nil, err
	}
	return f.files[dirID], nil
}

func (f *fakeStrmDriver) DownloadInfo(ctx context.Context, pickCode string) (*vfs.DownloadInfo, error) {
	f.downloadTimes = append(f.downloadTimes, time.Now())
	return &vfs.DownloadInfo{URL: f.downloadURL, PickCode: pickCode}, nil
}

type fakeEmptyExportDriver struct {
	*fakeStrmDriver
}

func (f *fakeEmptyExportDriver) ExportDirTreeEntries(ctx context.Context, dirID, rootPath string, timeout time.Duration) ([]vfs.File, error) {
	return nil, nil
}

func (f *fakeEmptyExportDriver) ExportDirTree(ctx context.Context, dirID string, timeout time.Duration) ([]string, error) {
	return nil, nil
}

type fakePathExportDriver struct {
	*fakeStrmDriver
	treePaths []string
}

func (f *fakePathExportDriver) ExportDirTree(ctx context.Context, dirID string, timeout time.Duration) ([]string, error) {
	return f.treePaths, nil
}

func TestWriteStrmFilesRejectsTraversalPath(t *testing.T) {
	baseDir := t.TempDir()
	outputDir := filepath.Join(baseDir, "out")

	created, skipped, overwritten, failed := WriteStrmFiles(
		"http://127.0.0.1:2083",
		"overwrite",
		0,
		[]MediaEntry{
			{Path: "root/movie.mkv"},
			{Path: "root/../escape.mkv"},
		},
		outputDir,
		"root",
		func(string, ...interface{}) {},
	)

	if created != 1 || skipped != 0 || overwritten != 0 || failed != 1 {
		t.Fatalf("unexpected stats: created=%d skipped=%d overwritten=%d failed=%d", created, skipped, overwritten, failed)
	}
	if _, err := os.Stat(filepath.Join(outputDir, "movie.strm")); err != nil {
		t.Fatalf("expected safe STRM file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "escape.strm")); !os.IsNotExist(err) {
		t.Fatalf("traversal STRM should not be written outside output dir, err=%v", err)
	}
}

func TestWriteStrmFilesPrefersPickCodeURL(t *testing.T) {
	outputDir := t.TempDir()

	created, skipped, overwritten, failed := WriteStrmFiles(
		"http://127.0.0.1:2083",
		"overwrite",
		0,
		[]MediaEntry{{Path: "root/怒火街头 (2011)/Season 1/怒火街头 + final.mkv", PickCode: "abc 123+456"}},
		outputDir,
		"root",
		func(string, ...interface{}) {},
	)

	if created != 1 || skipped != 0 || overwritten != 0 || failed != 0 {
		t.Fatalf("unexpected stats: created=%d skipped=%d overwritten=%d failed=%d", created, skipped, overwritten, failed)
	}
	content, err := os.ReadFile(filepath.Join(outputDir, "怒火街头 (2011)", "Season 1", "怒火街头 + final.strm"))
	if err != nil {
		t.Fatalf("read STRM: %v", err)
	}
	want := "http://127.0.0.1:2083/strm/api/302?pickcode=abc%20123%2B456&path=root%2F怒火街头%20%282011%29%2FSeason%201%2F怒火街头%20%2B%20final.mkv"
	if string(content) != want {
		t.Fatalf("unexpected STRM content:\n got: %s\nwant: %s", string(content), want)
	}
	parsed, err := url.Parse(string(content))
	if err != nil {
		t.Fatalf("parse STRM URL: %v", err)
	}
	if got := parsed.Query().Get("pickcode"); got != "abc 123+456" {
		t.Fatalf("pickcode = %q", got)
	}
	if got := parsed.Query().Get("path"); got != "root/怒火街头 (2011)/Season 1/怒火街头 + final.mkv" {
		t.Fatalf("path = %q", got)
	}
	legacy, err := url.Parse("http://127.0.0.1:2083/strm/api/302?pickcode=abc+123%2B456&path=root%2F%E6%80%92%E7%81%AB%E8%A1%97%E5%A4%B4+%282011%29%2FSeason+1%2F%E6%80%92%E7%81%AB%E8%A1%97%E5%A4%B4+%2B+final.mkv")
	if err != nil {
		t.Fatalf("parse legacy STRM URL: %v", err)
	}
	if got := legacy.Query().Get("pickcode"); got != "abc 123+456" {
		t.Fatalf("legacy pickcode = %q", got)
	}
	if got := legacy.Query().Get("path"); got != "root/怒火街头 (2011)/Season 1/怒火街头 + final.mkv" {
		t.Fatalf("legacy path = %q", got)
	}
}

func TestWriteStrmFilesCanWritePathURL(t *testing.T) {
	outputDir := t.TempDir()

	created, skipped, overwritten, failed, _ := WriteStrmFilesDetailed(
		"http://127.0.0.1:2083",
		"overwrite",
		0,
		[]MediaEntry{{Path: "root/movie.mkv", PickCode: "abc123"}},
		outputDir,
		"root",
		false,
		func(string, ...interface{}) {},
	)

	if created != 1 || skipped != 0 || overwritten != 0 || failed != 0 {
		t.Fatalf("unexpected stats: created=%d skipped=%d overwritten=%d failed=%d", created, skipped, overwritten, failed)
	}
	content, err := os.ReadFile(filepath.Join(outputDir, "movie.strm"))
	if err != nil {
		t.Fatalf("read STRM: %v", err)
	}
	want := "http://127.0.0.1:2083/strm/api/302?path=root%2Fmovie.mkv"
	if string(content) != want {
		t.Fatalf("unexpected STRM content:\n got: %s\nwant: %s", string(content), want)
	}
}

func TestWriteStrmFilesNormalizesOverwriteMode(t *testing.T) {
	outputDir := t.TempDir()
	strmPath := filepath.Join(outputDir, "movie.strm")
	if err := os.WriteFile(strmPath, []byte("old"), 0644); err != nil {
		t.Fatalf("seed STRM: %v", err)
	}

	created, skipped, overwritten, failed, _ := WriteStrmFilesDetailed(
		"http://127.0.0.1:2083",
		" Overwrite ",
		0,
		[]MediaEntry{{Path: "root/movie.mkv", PickCode: "new-pc"}},
		outputDir,
		"root",
		true,
		func(string, ...interface{}) {},
	)

	if created != 0 || skipped != 0 || overwritten != 1 || failed != 0 {
		t.Fatalf("unexpected stats: created=%d skipped=%d overwritten=%d failed=%d", created, skipped, overwritten, failed)
	}
	content, err := os.ReadFile(strmPath)
	if err != nil {
		t.Fatalf("read STRM: %v", err)
	}
	want := "http://127.0.0.1:2083/strm/api/302?pickcode=new-pc&path=root%2Fmovie.mkv"
	if string(content) != want {
		t.Fatalf("unexpected STRM content:\n got: %s\nwant: %s", string(content), want)
	}
}

func TestWriteStrmFilesShortensLongOutputNames(t *testing.T) {
	outputDir := t.TempDir()
	longTitle := strings.Repeat("王牌部队", 35)
	sourcePath := "root/国产剧/王牌部队 (2026)/Season 1/" + longTitle + " - S01E01 - 2160p - H265 - DDP 5.1 - ADWeb.mkv"

	created, skipped, overwritten, failed, written := WriteStrmFilesDetailed(
		"http://127.0.0.1:2083",
		"overwrite",
		0,
		[]MediaEntry{{Path: sourcePath, PickCode: "pc-long-name"}},
		outputDir,
		"root",
		true,
		func(string, ...interface{}) {},
	)

	if created != 1 || skipped != 0 || overwritten != 0 || failed != 0 {
		t.Fatalf("unexpected stats: created=%d skipped=%d overwritten=%d failed=%d", created, skipped, overwritten, failed)
	}
	if len(written) != 1 {
		t.Fatalf("expected one written STRM, got %d", len(written))
	}
	if !strings.Contains(filepath.Base(written[0].StrmRelPath), "~") {
		t.Fatalf("expected STRM filename to be shortened with a hash suffix, got %s", written[0].StrmRelPath)
	}
	if filepath.Ext(written[0].StrmRelPath) != ".strm" {
		t.Fatalf("expected .strm extension, got %s", written[0].StrmRelPath)
	}
	for _, part := range strings.Split(filepath.ToSlash(written[0].StrmRelPath), "/") {
		if len([]byte(part)) > maxOutputNameBytes {
			t.Fatalf("path component too long: %d bytes in %q", len([]byte(part)), part)
		}
	}
	content, err := os.ReadFile(filepath.Join(outputDir, filepath.FromSlash(written[0].StrmRelPath)))
	if err != nil {
		t.Fatalf("read shortened STRM: %v", err)
	}
	want := "http://127.0.0.1:2083/strm/api/302?pickcode=pc-long-name&path=root%2F国产剧%2F王牌部队%20%282026%29%2FSeason%201%2F" + longTitle + "%20-%20S01E01%20-%202160p%20-%20H265%20-%20DDP%205.1%20-%20ADWeb.mkv"
	if string(content) != want {
		t.Fatalf("unexpected STRM content:\n got: %s\nwant: %s", string(content), want)
	}
}

func TestGenerateForEntriesOnlyWritesProvidedFiles(t *testing.T) {
	outputDir := t.TempDir()
	drv := &fakeStrmDriver{
		filesByPath: map[string]vfs.File{
			"video/每日更新/movie.mkv": {Name: "movie.mkv", PickCode: "pc-movie"},
		},
	}

	stats, err := GenerateForEntries(
		context.Background(),
		drv,
		"video/每日更新",
		outputDir,
		[]MediaEntry{
			{Path: "video/每日更新/movie.mkv"},
			{Path: "video/每日更新/movie.nfo"},
			{Path: "video/其他/other.mkv"},
		},
		TaskConfig{Name: "每日更新", Mode: "overwrite", StrmFormat: "pickcode"},
		GenConfig{
			RedirectHost: "http://127.0.0.1:2083",
			MediaExtMap:  map[string]bool{".mkv": true},
		},
		func(string, ...interface{}) {},
	)
	if err != nil {
		t.Fatalf("GenerateForEntries: %v", err)
	}
	if stats.MediaTotal != 1 || stats.Created != 1 || stats.Skipped != 0 || stats.Overwritten != 0 || stats.Failed != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(stats.Expected) != 0 {
		t.Fatalf("incremental generation must not expose a full expected set: %#v", stats.Expected)
	}
	if drv.getByPathCalls != 1 {
		t.Fatalf("expected one GetFileByPath call, got %d", drv.getByPathCalls)
	}
	content, err := os.ReadFile(filepath.Join(outputDir, "movie.strm"))
	if err != nil {
		t.Fatalf("read STRM: %v", err)
	}
	want := "http://127.0.0.1:2083/strm/api/302?pickcode=pc-movie&path=video%2F每日更新%2Fmovie.mkv"
	if string(content) != want {
		t.Fatalf("unexpected STRM content:\n got: %s\nwant: %s", string(content), want)
	}
	if _, err := os.Stat(filepath.Join(outputDir, "other.strm")); !os.IsNotExist(err) {
		t.Fatalf("outside-root STRM should not be written, err=%v", err)
	}
}

func TestGenerateForEntriesPathModeDoesNotResolvePickCode(t *testing.T) {
	outputDir := t.TempDir()
	drv := &fakeStrmDriver{}

	stats, err := GenerateForEntries(
		context.Background(),
		drv,
		"video/每日更新",
		outputDir,
		[]MediaEntry{{Path: "video/每日更新/movie.mkv"}},
		TaskConfig{Name: "每日更新", Mode: "overwrite", StrmFormat: "path"},
		GenConfig{
			RedirectHost: "http://127.0.0.1:2083",
			MediaExtMap:  map[string]bool{".mkv": true},
		},
		func(string, ...interface{}) {},
	)
	if err != nil {
		t.Fatalf("GenerateForEntries: %v", err)
	}
	if stats.Created != 1 || stats.Failed != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(stats.Expected) != 0 {
		t.Fatalf("incremental generation must not expose a full expected set: %#v", stats.Expected)
	}
	if drv.getByPathCalls != 0 {
		t.Fatalf("expected no GetFileByPath calls, got %d", drv.getByPathCalls)
	}
	content, err := os.ReadFile(filepath.Join(outputDir, "movie.strm"))
	if err != nil {
		t.Fatalf("read STRM: %v", err)
	}
	want := "http://127.0.0.1:2083/strm/api/302?path=video%2F每日更新%2Fmovie.mkv"
	if string(content) != want {
		t.Fatalf("unexpected STRM content:\n got: %s\nwant: %s", string(content), want)
	}
}

func TestGenerateForEntriesUsesConfiguredRedirectHost(t *testing.T) {
	outputDir := t.TempDir()
	drv := &fakeStrmDriver{}

	_, err := GenerateForEntries(
		context.Background(),
		drv,
		"video/副库",
		outputDir,
		[]MediaEntry{{Path: "video/副库/movie.mkv"}},
		TaskConfig{Name: "副库", Mode: "overwrite", StrmFormat: "path"},
		GenConfig{
			RedirectHost: "http://127.0.0.1:2077",
			MediaExtMap:  map[string]bool{".mkv": true},
		},
		func(string, ...interface{}) {},
	)
	if err != nil {
		t.Fatalf("GenerateForEntries: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(outputDir, "movie.strm"))
	if err != nil {
		t.Fatalf("read STRM: %v", err)
	}
	want := "http://127.0.0.1:2077/strm/api/302?path=video%2F副库%2Fmovie.mkv"
	if string(content) != want {
		t.Fatalf("unexpected STRM content:\n got: %s\nwant: %s", string(content), want)
	}
}

func TestGenerateForPathStopsWhenPickCodeExportIsEmpty(t *testing.T) {
	drv := &fakeEmptyExportDriver{fakeStrmDriver: &fakeStrmDriver{
		filesByPath: map[string]vfs.File{
			"root": {ID: "root-id", Name: "root", IsDirFlag: 1},
		},
	}}

	stats, err := GenerateForPath(
		context.Background(),
		drv,
		"root",
		t.TempDir(),
		TaskConfig{Name: "empty export", Mode: "overwrite", StrmFormat: "pickcode"},
		GenConfig{
			RedirectHost: "http://127.0.0.1:2083",
			MediaExtMap:  map[string]bool{".mkv": true},
		},
		func(string, ...interface{}) {},
	)
	if err == nil || !strings.Contains(err.Error(), "返回空列表") {
		t.Fatalf("expected empty export error, got stats=%+v err=%v", stats, err)
	}
	if len(drv.listCalls) != 0 {
		t.Fatalf("empty export must not fall back to ListFiles, calls=%#v", drv.listCalls)
	}
}

func TestGenerateForPathStopsWhenPathExportIsEmpty(t *testing.T) {
	drv := &fakeEmptyExportDriver{fakeStrmDriver: &fakeStrmDriver{
		filesByPath: map[string]vfs.File{
			"root": {ID: "root-id", Name: "root", IsDirFlag: 1},
		},
	}}

	stats, err := GenerateForPath(
		context.Background(),
		drv,
		"root",
		t.TempDir(),
		TaskConfig{Name: "empty path export", Mode: "overwrite", StrmFormat: "path"},
		GenConfig{
			RedirectHost: "http://127.0.0.1:2083",
			MediaExtMap:  map[string]bool{".mkv": true},
		},
		func(string, ...interface{}) {},
	)
	if err == nil || !strings.Contains(err.Error(), "返回空列表") {
		t.Fatalf("expected empty export error, got stats=%+v err=%v", stats, err)
	}
	if len(drv.listCalls) != 0 {
		t.Fatalf("empty export must not fall back to ListFiles, calls=%#v", drv.listCalls)
	}
}

func TestGenerateForPathRestoresRootPrefixForPathExport(t *testing.T) {
	outputDir := t.TempDir()
	drv := &fakePathExportDriver{
		fakeStrmDriver: &fakeStrmDriver{
			filesByPath: map[string]vfs.File{
				"media/电影/亚太电影": {ID: "root-id", Name: "亚太电影", IsDirFlag: 1},
			},
		},
		treePaths: []string{
			"电影/亚太电影/2025/战疫前线 (2025) {tmdb-1406357}/战疫前线 (2025) - 1080p.BluRay.Remux.H.264.24fps.DTS-HD MA 5.1-404.mkv",
		},
	}

	stats, err := GenerateForPath(
		context.Background(),
		drv,
		"media/电影/亚太电影",
		outputDir,
		TaskConfig{Name: "亚太电影", Mode: "overwrite", StrmFormat: "path"},
		GenConfig{
			RedirectHost: "http://127.0.0.1:2083",
			MediaExtMap:  map[string]bool{".mkv": true},
		},
		func(string, ...interface{}) {},
	)
	if err != nil {
		t.Fatalf("GenerateForPath: %v", err)
	}
	if stats.Created != 1 || stats.Failed != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(stats.Expected) != 1 || !strings.HasSuffix(stats.Expected[0], ".strm") {
		t.Fatalf("unexpected full expected set: %#v", stats.Expected)
	}
	content, err := os.ReadFile(filepath.Join(outputDir, "2025", "战疫前线 (2025) {tmdb-1406357}", "战疫前线 (2025) - 1080p.BluRay.Remux.H.264.24fps.DTS-HD MA 5.1-404.strm"))
	if err != nil {
		t.Fatalf("read STRM: %v", err)
	}
	want := "http://127.0.0.1:2083/strm/api/302?path=media%2F电影%2F亚太电影%2F2025%2F战疫前线%20%282025%29%20%7Btmdb-1406357%7D%2F战疫前线%20%282025%29%20-%201080p.BluRay.Remux.H.264.24fps.DTS-HD%20MA%205.1-404.mkv"
	if string(content) != want {
		t.Fatalf("unexpected STRM content:\n got: %s\nwant: %s", string(content), want)
	}
}

func TestDownloadMetadataFilesSkipsExistingFiles(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("new metadata"))
	}))
	defer server.Close()

	outputDir := t.TempDir()
	metadataPath := filepath.Join(outputDir, "movie.nfo")
	if err := os.WriteFile(metadataPath, []byte("old metadata"), 0644); err != nil {
		t.Fatalf("seed metadata: %v", err)
	}
	drv := &fakeStrmDriver{downloadURL: server.URL}

	downloaded, skipped, overwritten, failed := DownloadMetadataFiles(
		context.Background(),
		drv,
		0,
		[]MediaEntry{{Path: "root/movie.nfo", PickCode: "pc"}},
		outputDir,
		"root",
		func(string, ...interface{}) {},
	)

	if downloaded != 0 || skipped != 1 || overwritten != 0 || failed != 0 {
		t.Fatalf("unexpected stats: downloaded=%d skipped=%d overwritten=%d failed=%d", downloaded, skipped, overwritten, failed)
	}
	content, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatalf("read metadata: %v", err)
	}
	if string(content) != "old metadata" {
		t.Fatalf("existing metadata was overwritten: %q", string(content))
	}
}

func TestDownloadMetadataFilesCachesDirectoryListings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("metadata"))
	}))
	defer server.Close()

	drv := &fakeStrmDriver{
		files: map[string][]vfs.File{
			"0": {
				{ID: "root-id", Name: "root", IsDirFlag: 1},
			},
			"root-id": {
				{ID: "dir-id", Name: "dir", IsDirFlag: 1},
			},
			"dir-id": {
				{ID: "a-id", Name: "a.nfo", PickCode: "pc-a"},
				{ID: "b-id", Name: "b.nfo", PickCode: "pc-b"},
			},
		},
		listCalls:   make(map[string]int),
		downloadURL: server.URL,
	}

	outputDir := t.TempDir()
	files := []MediaEntry{
		{Path: "root/dir/a.nfo"},
		{Path: "root/dir/b.nfo"},
	}
	downloaded, skipped, overwritten, failed := DownloadMetadataFiles(context.Background(), drv, 0, files, outputDir, "root", func(string, ...interface{}) {})

	if downloaded != 2 || skipped != 0 || overwritten != 0 || failed != 0 {
		t.Fatalf("unexpected stats: downloaded=%d skipped=%d overwritten=%d failed=%d", downloaded, skipped, overwritten, failed)
	}
	if drv.getByPathCalls != 0 {
		t.Fatalf("GetFileByPath called %d times", drv.getByPathCalls)
	}
	if drv.listCalls["0"] != 1 || drv.listCalls["root-id"] != 1 || drv.listCalls["dir-id"] != 1 {
		t.Fatalf("unexpected list calls: %#v", drv.listCalls)
	}
	if len(drv.downloadTimes) != 2 || drv.downloadTimes[1].Sub(drv.downloadTimes[0]) < 900*time.Millisecond {
		t.Fatalf("download URL requests were not limited to 1 QPS: %#v", drv.downloadTimes)
	}
	if _, err := os.Stat(filepath.Join(outputDir, "dir", "a.nfo")); err != nil {
		t.Fatalf("metadata file was not downloaded: %v", err)
	}
}

func TestDownloadMetadataFilesRejectsTraversalPath(t *testing.T) {
	baseDir := t.TempDir()
	outputDir := filepath.Join(baseDir, "out")
	drv := &fakeStrmDriver{}

	downloaded, skipped, overwritten, failed := DownloadMetadataFiles(
		context.Background(),
		drv,
		0,
		[]MediaEntry{{Path: "root/../escape.nfo", PickCode: "pc"}},
		outputDir,
		"root",
		func(string, ...interface{}) {},
	)

	if downloaded != 0 || skipped != 0 || overwritten != 0 || failed != 1 {
		t.Fatalf("unexpected stats: downloaded=%d skipped=%d overwritten=%d failed=%d", downloaded, skipped, overwritten, failed)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "escape.nfo")); !os.IsNotExist(err) {
		t.Fatalf("traversal metadata should not be written outside output dir, err=%v", err)
	}
}

func TestDownloadMetadataFilesCachesListFailure(t *testing.T) {
	drv := &fakeStrmDriver{
		files: map[string][]vfs.File{
			"0": {
				{ID: "root-id", Name: "root", IsDirFlag: 1},
			},
			"root-id": {
				{ID: "dir-id", Name: "dir", IsDirFlag: 1},
			},
		},
		listCalls:  make(map[string]int),
		listErrors: map[string]error{"dir-id": fmt.Errorf("list files failed: 405 blocked")},
	}

	files := []MediaEntry{
		{Path: "root/dir/a.nfo"},
		{Path: "root/dir/b.nfo"},
	}
	downloaded, _, _, failed := DownloadMetadataFiles(context.Background(), drv, 0, files, t.TempDir(), "root", func(string, ...interface{}) {})

	if downloaded != 0 || failed != 2 {
		t.Fatalf("unexpected stats: downloaded=%d failed=%d", downloaded, failed)
	}
	if drv.listCalls["dir-id"] != 1 {
		t.Fatalf("expected failed directory to be listed once, calls=%#v", drv.listCalls)
	}
}

type fakeCDNClientDriver struct {
	*fakeStrmDriver
	client *http.Client
}

func (f *fakeCDNClientDriver) CDNClient() *http.Client { return f.client }

func TestDownloadMetadataFilesFallsBackWhenCDNClientNil(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("metadata"))
	}))
	defer server.Close()

	drv := &fakeCDNClientDriver{
		fakeStrmDriver: &fakeStrmDriver{downloadURL: server.URL},
		client:         nil,
	}
	outputDir := t.TempDir()

	downloaded, skipped, overwritten, failed := DownloadMetadataFiles(
		context.Background(),
		drv,
		0,
		[]MediaEntry{{Path: "root/movie.nfo", PickCode: "pc"}},
		outputDir,
		"root",
		func(string, ...interface{}) {},
	)

	if downloaded != 1 || skipped != 0 || overwritten != 0 || failed != 0 {
		t.Fatalf("unexpected stats: downloaded=%d skipped=%d overwritten=%d failed=%d", downloaded, skipped, overwritten, failed)
	}
	content, err := os.ReadFile(filepath.Join(outputDir, "movie.nfo"))
	if err != nil {
		t.Fatalf("read metadata: %v", err)
	}
	if string(content) != "metadata" {
		t.Fatalf("metadata content = %q, want %q", string(content), "metadata")
	}
}

func TestDownloadMetadataFilesUsesProvidedCDNClient(t *testing.T) {
	var hits int
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("from-cdn-client")),
			Request:    r,
		}, nil
	})}

	drv := &fakeCDNClientDriver{
		fakeStrmDriver: &fakeStrmDriver{downloadURL: "https://cdn.example.test/movie.nfo"},
		client:         client,
	}
	outputDir := t.TempDir()

	downloaded, _, _, failed := DownloadMetadataFiles(
		context.Background(),
		drv,
		0,
		[]MediaEntry{{Path: "root/movie.nfo", PickCode: "pc"}},
		outputDir,
		"root",
		func(string, ...interface{}) {},
	)

	if downloaded != 1 || failed != 0 {
		t.Fatalf("unexpected stats: downloaded=%d failed=%d", downloaded, failed)
	}
	if hits != 1 {
		t.Fatalf("provided CDN client hits = %d, want 1", hits)
	}
	content, err := os.ReadFile(filepath.Join(outputDir, "movie.nfo"))
	if err != nil {
		t.Fatalf("read metadata: %v", err)
	}
	if string(content) != "from-cdn-client" {
		t.Fatalf("metadata content = %q, want %q", string(content), "from-cdn-client")
	}
}

func TestGenerateForEntriesCustomStoragePreservesLeadingSlash(t *testing.T) {
	outputDir := t.TempDir()
	stats, err := GenerateForEntries(
		context.Background(),
		&fakeStrmDriver{},
		"/Movies",
		outputDir,
		[]MediaEntry{{Path: "Movies/SciFi/Dune.mkv"}},
		TaskConfig{
			Name:        "alipan-movies",
			Path:        "/Movies",
			Mode:        "overwrite",
			StorageName: "my-alipan",
			StorageType: "alipan",
		},
		GenConfig{
			RedirectHost: "http://192.168.10.50:2083",
			MediaExtMap:  map[string]bool{".mkv": true},
		},
		func(string, ...interface{}) {},
	)
	if err != nil {
		t.Fatalf("GenerateForEntries failed: %v", err)
	}
	if stats.Created != 1 {
		t.Fatalf("expected 1 created strm, got %+v", stats)
	}
	gotBytes, err := os.ReadFile(filepath.Join(outputDir, "SciFi", "Dune.strm"))
	if err != nil {
		t.Fatalf("read generated strm: %v", err)
	}
	want := "http://192.168.10.50:2083/strm/api/302?storage=my-alipan&path=%2FMovies%2FSciFi%2FDune.mkv"
	if strings.TrimSpace(string(gotBytes)) != want {
		t.Fatalf("strm content = %q, want %q", strings.TrimSpace(string(gotBytes)), want)
	}
}
