package server

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

func TestNotificationEventForSubscriptionMapsToResourceSubscriber(t *testing.T) {
	if got := notificationEventForSystemLog("subscription", "订阅入库完成"); got != "resource_subscriber" {
		t.Fatalf("expected subscription category to map to resource_subscriber, got %q", got)
	}
	if !notificationEventAllowed([]string{"resource_subscriber"}, "subscription") {
		t.Fatalf("expected subscription event to be allowed when resource_subscriber is enabled")
	}
}

func TestMapPathHandlesMixedRelativeAndAbsoluteRoots(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	absRoot := filepath.Join(wd, "strm_out")
	relFile := filepath.Join(".", "strm_out", "Movies", "Demo.strm")
	mapped := mapPath(relFile, absRoot, "/media/strm")
	want := filepath.Join("/media/strm", "Movies", "Demo.strm")
	if mapped != want {
		t.Fatalf("expected mixed relative/absolute mapPath=%q, got %q", want, mapped)
	}
}

func TestFindOrganizerTaskBySourcePathForDriverIsolatesMultiCloud(t *testing.T) {
	cfg := &gcfg.Config{}
	cfg.Organizer.Tasks = []gcfg.OrganizerTask{
		{Name: "115-Task", Enabled: true, SourcePath: "/待整理", DriverName: "main-115"},
		{Name: "123-Task", Enabled: true, SourcePath: "/待整理", DriverName: "pan123-main"},
	}
	idx, task, err := findOrganizerTaskBySourcePathForDriver(cfg, "/待整理", "pan123-main")
	if err != nil {
		t.Fatalf("findOrganizerTaskBySourcePathForDriver failed: %v", err)
	}
	if idx != 1 || task.Name != "123-Task" {
		t.Fatalf("expected pan123-main task idx=1, got idx=%d name=%s", idx, task.Name)
	}
}

func TestBuildPipelineHintFromDispatchClearsSeasonForMovie(t *testing.T) {
	s1 := 1
	hint := buildPipelineHintFromDispatch(&sourceDispatchMediaHint{
		TMDBID:         550,
		MediaType:      "movie",
		CanonicalTitle: "Fight Club",
		SeasonNumber:   &s1,
	})
	if hint.SeasonNumber != nil {
		t.Fatalf("expected movie PipelineHint.SeasonNumber to be nil, got %d", *hint.SeasonNumber)
	}
}

type fakeUnsupportedActionUploader struct {
	uploadedName string
	uploadedSize int64
}

func (f *fakeUnsupportedActionUploader) ExecuteAction(_ context.Context, actionID string, _ map[string]any) (*vfsplugin.ActionResponse, error) {
	return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的操作: %s", actionID)
}

func (f *fakeUnsupportedActionUploader) ExecuteActionLong(_ context.Context, actionID string, _ map[string]any) (*vfsplugin.ActionResponse, error) {
	return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的操作: %s", actionID)
}

func (f *fakeUnsupportedActionUploader) UploadReader(_ context.Context, _ string, fileName string, fileSize int64, r io.ReadSeeker) error {
	_, _ = io.Copy(io.Discard, r)
	f.uploadedName = fileName
	f.uploadedSize = fileSize
	return nil
}

func TestUploadLocalFileToCloudDirFallsBackOnChineseUnsupportedError(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(tmpFile, []byte("hello-video"), 0644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	drv := &fakeUnsupportedActionUploader{}
	if err := uploadLocalFileToCloudDir(context.Background(), drv, "123pan-main", "0", tmpFile, "movie.mkv", 11); err != nil {
		t.Fatalf("expected fallback to vfs.Uploader on Chinese ErrCodeUnsupported, got err: %v", err)
	}
	if drv.uploadedName != "movie.mkv" || drv.uploadedSize != 11 {
		t.Fatalf("expected UploadReader to be called with movie.mkv (11 bytes), got name=%q size=%d", drv.uploadedName, drv.uploadedSize)
	}
}
