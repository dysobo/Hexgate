package main

import (
	"context"
	"reflect"
	"testing"

	sdkdriver "github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/sdk"
)

func TestResolveShareTransferTopLevelSelectiveFileNames(t *testing.T) {
	rootSnap := &sdkdriver.ShareSnapResp{}
	rootSnap.Data.List = []sdkdriver.ShareFile{
		{FileID: "root-dir-1", FileName: "某剧全集4K"},
	}

	// Full transfer (no requestedIDs) keeps root share folder name.
	full := resolveShareTransferTopLevel(context.Background(), nil, "sc", "rc", rootSnap, nil, nil)
	if !reflect.DeepEqual(full, []string{"某剧全集4K"}) {
		t.Fatalf("full transfer topLevel = %v, want [某剧全集4K]", full)
	}

	// Selective transfer with explicit file_names must use those exact filenames, not the share root folder.
	selective := resolveShareTransferTopLevel(
		context.Background(),
		nil,
		"sc",
		"rc",
		rootSnap,
		[]string{"ep-02", "ep-01"},
		[]string{"Show.S01E02.mkv", "Show.S01E01.mkv", "Show.S01E01.mkv"},
	)
	want := []string{"Show.S01E01.mkv", "Show.S01E02.mkv"}
	if !reflect.DeepEqual(selective, want) {
		t.Fatalf("selective transfer topLevel = %v, want %v", selective, want)
	}

	// Selective transfer matching root entries by ID without file_names picks only the matched entries.
	rootMulti := &sdkdriver.ShareSnapResp{}
	rootMulti.Data.List = []sdkdriver.ShareFile{
		{FileID: "f1", FileName: "Ep01.mkv"},
		{FileID: "f2", FileName: "Ep02.mkv"},
		{FileID: "f3", FileName: "Ep03.mkv"},
	}
	byID := resolveShareTransferTopLevel(context.Background(), nil, "sc", "rc", rootMulti, []string{"f2"}, nil)
	if !reflect.DeepEqual(byID, []string{"Ep02.mkv"}) {
		t.Fatalf("root-id selective topLevel = %v, want [Ep02.mkv]", byID)
	}
}
