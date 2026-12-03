package tool

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/stretchr/testify/require"
)

type cloudPlayTestDriver struct {
	driver.Driver
}

type staleCloudPlayTestDriver struct {
	driver.Driver
}

func (staleCloudPlayTestDriver) Link(context.Context, model.Obj, model.LinkArgs) (*model.Link, error) {
	return &model.Link{URL: "https://stale.example/video"}, errors.New("remote file missing")
}

type waitForDownloadTestTool struct {
	Tool
	statuses []*Status
	calls    int
}

func (w *waitForDownloadTestTool) Status(*DownloadTask) (*Status, error) {
	index := w.calls
	w.calls++
	if index >= len(w.statuses) {
		index = len(w.statuses) - 1
	}
	return w.statuses[index], nil
}

func TestCloudPlayUsesCanonicalCacheBeforeSourceMagnets(t *testing.T) {
	oldStorage := getCloudPlayStorage
	oldQuery := queryCloudCache
	oldResolve := resolveCloudCacheLink
	oldAttempt := attemptCloudMagnet
	t.Cleanup(func() {
		getCloudPlayStorage = oldStorage
		queryCloudCache = oldQuery
		resolveCloudCacheLink = oldResolve
		attemptCloudMagnet = oldAttempt
	})

	getCloudPlayStorage = func(string) driver.Driver { return cloudPlayTestDriver{} }
	queryCloudCache = func(driverType, name string) model.MagnetCache {
		require.Equal(t, "PikPak", driverType)
		require.Equal(t, "ABC-001.mp4", name)
		return model.MagnetCache{FileId: "cached-file", Name: name, DriverType: driverType}
	}
	resolveCloudCacheLink = func(context.Context, model.LinkArgs, string, driver.Driver, model.MagnetCache) (*model.Link, error) {
		return &model.Link{URL: "https://cache.example/video"}, nil
	}
	attempts := 0
	attemptCloudMagnet = func(context.Context, cloudPlaySession, model.SourceMagnet, time.Duration) (*model.Link, error) {
		attempts++
		return nil, errors.New("unexpected magnet attempt")
	}

	link, err := CloudPlay(context.Background(), model.LinkArgs{}, "PikPak", "/cloud", playbackFile("ABC-001.mp4"), model.SourceMagnet{ID: 1, WorkID: 3, MagnetURI: "magnet:?xt=one", Fingerprint: "one"}, 0)

	require.NoError(t, err)
	require.Equal(t, "https://cache.example/video", link.URL)
	require.Zero(t, attempts)
}

func TestCloudPlayKeepsStaleRemoteCacheAndTriesSourceMagnet(t *testing.T) {
	oldStorage := getCloudPlayStorage
	oldQuery := queryCloudCache
	oldResolve := resolveCloudCacheLink
	oldAttempt := attemptCloudMagnet
	oldUpdate := updateSourceMagnetError
	oldSelect := selectPlaybackMagnet
	t.Cleanup(func() {
		getCloudPlayStorage = oldStorage
		queryCloudCache = oldQuery
		resolveCloudCacheLink = oldResolve
		attemptCloudMagnet = oldAttempt
		updateSourceMagnetError = oldUpdate
		selectPlaybackMagnet = oldSelect
	})

	getCloudPlayStorage = func(string) driver.Driver { return cloudPlayTestDriver{} }
	cache := model.MagnetCache{ID: 7, FileId: "stale-file", Name: "ABC-001.mp4", DriverType: "115 Cloud"}
	queryCloudCache = func(string, string) model.MagnetCache { return cache }
	resolveCloudCacheLink = func(context.Context, model.LinkArgs, string, driver.Driver, model.MagnetCache) (*model.Link, error) {
		return nil, errors.New("remote file no longer exists")
	}
	attemptCloudMagnet = func(_ context.Context, _ cloudPlaySession, magnet model.SourceMagnet, _ time.Duration) (*model.Link, error) {
		return &model.Link{URL: "https://download.example/" + magnet.Fingerprint}, nil
	}
	updateSourceMagnetError = func(uint, string) error { return nil }
	selectPlaybackMagnet = func(uint, uint) error { return nil }

	link, err := CloudPlay(context.Background(), model.LinkArgs{}, "115 Cloud", "/cloud", playbackFile("ABC-001.mp4"), model.SourceMagnet{ID: 11, WorkID: 3, MagnetURI: "magnet:?xt=one", Fingerprint: "one"}, 0)

	require.NoError(t, err)
	require.Equal(t, "https://download.example/one", link.URL)
	require.Equal(t, uint(7), cache.ID)
}

func TestCloudPlayFailsWithSingleMagnetAttempt(t *testing.T) {
	oldStorage := getCloudPlayStorage
	oldQuery := queryCloudCache
	oldAttempt := attemptCloudMagnet
	oldUpdate := updateSourceMagnetError
	oldSelect := selectPlaybackMagnet
	t.Cleanup(func() {
		getCloudPlayStorage = oldStorage
		queryCloudCache = oldQuery
		attemptCloudMagnet = oldAttempt
		updateSourceMagnetError = oldUpdate
		selectPlaybackMagnet = oldSelect
	})

	getCloudPlayStorage = func(string) driver.Driver { return cloudPlayTestDriver{} }
	queryCloudCache = func(string, string) model.MagnetCache { return model.MagnetCache{} }
	attempts := 0
	attemptCloudMagnet = func(_ context.Context, session cloudPlaySession, magnet model.SourceMagnet, wait time.Duration) (*model.Link, error) {
		require.Equal(t, "PikPak", session.driverType)
		require.Equal(t, "selected", magnet.Fingerprint)
		require.Equal(t, 90*time.Second, wait)
		attempts++
		return nil, errors.New("selected magnet failed")
	}
	recorded := make(map[uint]string)
	updateSourceMagnetError = func(id uint, message string) error {
		recorded[id] = message
		return nil
	}
	selectPlaybackMagnet = func(uint, uint) error {
		t.Fatal("a failed magnet must not be selected")
		return nil
	}

	_, err := CloudPlay(context.Background(), model.LinkArgs{}, "PikPak", "/cloud", playbackFile("ABC-001.mp4"), model.SourceMagnet{ID: 1, WorkID: 9, MagnetURI: "magnet:?xt=selected", Fingerprint: "selected", Selected: true}, 90*time.Second)

	require.Error(t, err)
	require.Contains(t, err.Error(), "selected magnet failed")
	require.Equal(t, "selected magnet failed", recorded[1])
	require.Equal(t, 1, attempts)
}

func TestCloudPlaySelectsSuccessfulMagnetAndClearsError(t *testing.T) {
	oldStorage := getCloudPlayStorage
	oldQuery := queryCloudCache
	oldAttempt := attemptCloudMagnet
	oldUpdate := updateSourceMagnetError
	oldSelect := selectPlaybackMagnet
	t.Cleanup(func() {
		getCloudPlayStorage = oldStorage
		queryCloudCache = oldQuery
		attemptCloudMagnet = oldAttempt
		updateSourceMagnetError = oldUpdate
		selectPlaybackMagnet = oldSelect
	})

	getCloudPlayStorage = func(string) driver.Driver { return cloudPlayTestDriver{} }
	queryCloudCache = func(string, string) model.MagnetCache { return model.MagnetCache{} }
	attemptCloudMagnet = func(context.Context, cloudPlaySession, model.SourceMagnet, time.Duration) (*model.Link, error) {
		return &model.Link{URL: "https://download.example/success"}, nil
	}
	recorded := make(map[uint]string)
	updateSourceMagnetError = func(id uint, message string) error {
		recorded[id] = message
		return nil
	}
	var selectedWorkID, selectedMagnetID uint
	selectPlaybackMagnet = func(workID, magnetID uint) error {
		selectedWorkID, selectedMagnetID = workID, magnetID
		return nil
	}

	link, err := CloudPlay(context.Background(), model.LinkArgs{}, "PikPak", "/cloud", playbackFile("ABC-001.mp4"), model.SourceMagnet{ID: 2, WorkID: 9, MagnetURI: "magnet:?xt=next", Fingerprint: "next"}, 0)

	require.NoError(t, err)
	require.Equal(t, "https://download.example/success", link.URL)
	require.Equal(t, uint(9), selectedWorkID)
	require.Equal(t, uint(2), selectedMagnetID)
	require.Empty(t, recorded[2])
}

func TestWaitForDownloadHonorsConfiguredWait(t *testing.T) {
	oldInterval := downloadPollInterval
	downloadPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { downloadPollInterval = oldInterval })

	start := time.Now()
	_, err := waitForDownload(&DownloadTask{tool: &waitForDownloadTestTool{statuses: []*Status{{Progress: 10}}}}, 60*time.Millisecond)
	elapsed := time.Since(start)

	require.EqualError(t, err, "文件仍未下载完成")
	require.Less(t, elapsed, time.Second)
}

func TestWaitForDownloadReturnsCompletedStatus(t *testing.T) {
	oldInterval := downloadPollInterval
	downloadPollInterval = time.Millisecond
	t.Cleanup(func() { downloadPollInterval = oldInterval })

	tool := &waitForDownloadTestTool{statuses: []*Status{{Progress: 10}, {Progress: 99.995}}}
	status, err := waitForDownload(&DownloadTask{tool: tool}, time.Second)

	require.NoError(t, err)
	require.InDelta(t, 99.995, status.Progress, 1e-9)
	require.Equal(t, 2, tool.calls)
}

func TestGetLinkByCacheDiscardsLinkReturnedWithError(t *testing.T) {
	for _, driverType := range []string{"PikPak", "115 Cloud"} {
		t.Run(driverType, func(t *testing.T) {
			link, err := getLinkByCache(
				context.Background(),
				model.LinkArgs{},
				driverType,
				staleCloudPlayTestDriver{},
				model.MagnetCache{FileId: "stale", Option: map[string]string{"pickCode": "stale"}},
			)

			require.NoError(t, err)
			require.Nil(t, link)
		})
	}
}

func playbackFile(name string) *model.EmbyFileObj {
	return &model.EmbyFileObj{ObjThumb: model.ObjThumb{Object: model.Object{Name: name, Path: "actor"}}}
}
