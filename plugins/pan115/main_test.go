//go:build linux

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SheltonZhu/115driver/pkg/driver"

	"github.com/wenfer/YiJie-plugins/sdk/plugin"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonHTTPResponse(status int, payload any) *http.Response {
	b, _ := json.Marshal(payload)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(string(b))),
	}
}

type testClientWrapper struct {
	*driver.Pan115Client
	downloadFn func(pickCode, ua string) (*driver.DownloadInfo, error)
	offlineFn  func(uris []string, saveDirID string) ([]string, error)
}

func (w *testClientWrapper) DownloadWithUA(pickCode, ua string) (*driver.DownloadInfo, error) {
	if w.downloadFn != nil {
		return w.downloadFn(pickCode, ua)
	}
	return w.Pan115Client.DownloadWithUA(pickCode, ua)
}

func (w *testClientWrapper) AddOfflineTaskURIs(uris []string, saveDirID string, opts ...driver.OfflineOption) ([]string, error) {
	if w.offlineFn != nil {
		return w.offlineFn(uris, saveDirID)
	}
	return w.Pan115Client.AddOfflineTaskURIs(uris, saveDirID, opts...)
}

func (w *testClientWrapper) QRCodeLoginWithApp(s *driver.QRCodeSession, app driver.LoginApp) (*driver.Credential, error) {
	return w.Pan115Client.QRCodeLoginWithApp(s, app)
}

const sample115Cookie = "UID=123456_A1_1700000000; CID=abc123cid; SEID=xyz789seid; KID=kid456"

func TestPan115ManifestValidation(t *testing.T) {
	if err := plugin.ValidateManifest(pan115Manifest); err != nil {
		t.Fatalf("ValidateManifest(pan115Manifest) failed: %v", err)
	}
	if pan115Manifest.ContractVersion != "1.2" {
		t.Fatalf("expected ContractVersion 1.2, got %q", pan115Manifest.ContractVersion)
	}
	if pan115Manifest.Sandbox == nil || !pan115Manifest.Sandbox.RequireOutboundProxy {
		t.Fatalf("expected Sandbox.RequireOutboundProxy=true")
	}
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiFileList); err != nil {
		t.Fatalf("expected 115 webapi to be allowed by manifest permissions: %v", err)
	}
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, driver.ApiDownloadGetUrl); err != nil {
		t.Fatalf("expected 115 proapi to be allowed by manifest permissions: %v", err)
	}
	if err := plugin.CheckNetworkPermission(pan115Manifest.Permissions, "https://example.com/evil"); err == nil {
		t.Fatalf("expected unrelated external domain to be denied")
	}
}

func TestPan115ConfigureValidation(t *testing.T) {
	a := newPan115Adapter()
	// Empty cookie should succeed during Configure (deferred QR login), reporting unhealthy until configured.
	if err := a.Configure(context.Background(), map[string]string{}); err != nil {
		t.Fatalf("expected empty cookie Configure to defer auth cleanly, got %v", err)
	}
	if ok, _ := a.Health(context.Background()); ok {
		t.Fatalf("expected Health=false when cookie is empty")
	}
	if err := a.Configure(context.Background(), map[string]string{"cookie": "invalid"}); err == nil {
		t.Fatalf("expected error when non-empty cookie misses UID/CID/SEID")
	}

	err := a.Configure(context.Background(), map[string]string{
		"cookie":     sample115Cookie,
		"root_path":  "Movies",
		"user_agent": "Custom115UA/1.0",
		"mode":       "redirect",
		"ttl_sec":    "600",
	})
	if err != nil {
		t.Fatalf("Configure valid config failed: %v", err)
	}
	_, rootPath, offlineDir, ua, mode, ttlSec, err := a.snapshot()
	if err != nil {
		t.Fatalf("snapshot error: %v", err)
	}
	if rootPath != "/Movies" || offlineDir != "/Movies" {
		t.Fatalf("unexpected paths: root=%q offline=%q", rootPath, offlineDir)
	}
	if ua != "Custom115UA/1.0" || mode != "redirect" || ttlSec != 600 {
		t.Fatalf("unexpected settings: ua=%q mode=%q ttl=%d", ua, mode, ttlSec)
	}
}

func TestPan115HealthListDirSearchAndOffline(t *testing.T) {
	var seenQueries []string
	var offlineSavedCID string

	mockRT := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		u := req.URL.String()
		seenQueries = append(seenQueries, req.URL.Host+req.URL.Path+"?"+req.URL.RawQuery)

		switch {
		case req.URL.Host == "my.115.com" && req.URL.Query().Get("ac") == "status":
			return jsonHTTPResponse(http.StatusOK, map[string]any{"state": true}), nil

		case req.URL.Host == "webapi.115.com" && req.URL.Path == "/files/getid":
			p := req.URL.Query().Get("path")
			if p == "Movies" || p == "Movies/SciFi" || p == "Downloads" {
				return jsonHTTPResponse(http.StatusOK, map[string]any{
					"state": true,
					"id":    "288888",
				}), nil
			}
			return jsonHTTPResponse(http.StatusOK, map[string]any{"state": true, "id": "0"}), nil

		case req.URL.Host == "webapi.115.com" && req.URL.Path == "/files":
			cid := req.URL.Query().Get("cid")
			offset := req.URL.Query().Get("offset")
			if cid != "288888" && cid != "999111" {
				t.Fatalf("unexpected cid requested: %s (%s)", cid, u)
			}
			if offset == "2" {
				return jsonHTTPResponse(http.StatusOK, map[string]any{
					"state": true,
					"cid":   cid,
					"count": 3,
					"data": []map[string]any{
						{
							"fid": "1003",
							"pid": cid,
							"cid": cid,
							"n":   "Dune.2024.mkv",
							"s":   "4294967296",
							"pc":  "pc_dune_2024",
							"tp":  "1700000100",
						},
					},
				}), nil
			}
			return jsonHTTPResponse(http.StatusOK, map[string]any{
				"state": true,
				"cid":   cid,
				"count": 3,
				"data": []map[string]any{
					{
						"fid": "",
						"pid": cid,
						"cid": "288889",
						"n":   "SubDir",
						"s":   "0",
						"tp":  "1700000000",
					},
					{
						"fid": "1002",
						"pid": cid,
						"cid": cid,
						"n":   "Blade.Runner.mkv",
						"s":   "2147483648",
						"pc":  "pc_blade_runner",
						"tp":  "1700000050",
					},
				},
			}), nil

		case req.URL.Host == "webapi.115.com" && req.URL.Path == "/files/get_info":
			fid := req.URL.Query().Get("file_id")
			return jsonHTTPResponse(http.StatusOK, map[string]any{
				"state": true,
				"data": []map[string]any{
					{
						"fid": fid,
						"n":   "ByFileID.mkv",
						"pc":  "pc_resolved_by_fid",
						"s":   "1024",
					},
				},
			}), nil

		case req.URL.Host == "webapi.115.com" && req.URL.Path == "/files/search":
			return jsonHTTPResponse(http.StatusOK, map[string]any{
				"state": true,
				"count": 1,
				"data": []map[string]any{
					{
						"fid": "5001",
						"cid": "288888",
						"n":   "Interstellar.mkv",
						"s":   "8589934592",
						"pc":  "pc_interstellar",
						"tp":  "1700000200",
					},
				},
			}), nil

		case req.URL.Host == "lixian.115.com" && req.URL.Query().Get("ac") == "task_lists":
			return jsonHTTPResponse(http.StatusOK, map[string]any{
				"state":      true,
				"page":       1,
				"page_count": 1,
				"tasks": []map[string]any{
					{
						"info_hash":   "hash_abc123",
						"name":        "Interstellar.4K",
						"status":      2,
						"percentDone": 100.0,
					},
					{
						"info_hash":   "hash_running",
						"name":        "Matrix.4K",
						"status":      1,
						"percentDone": 42.5,
					},
				},
			}), nil

		default:
			t.Fatalf("unexpected HTTP call in unit test: %s %s", req.Method, u)
			return nil, nil
		}
	})

	a := newPan115Adapter()
	a.httpFactory = func(timeout ...time.Duration) *http.Client {
		d := 30 * time.Second
		if len(timeout) > 0 && timeout[0] > 0 {
			d = timeout[0]
		}
		return &http.Client{Transport: mockRT, Timeout: d}
	}
	a.clientFactory = func(httpCli *http.Client, ua string, cr *driver.Credential) pan115Client {
		realCli := driver.New(driver.WithClient(httpCli), driver.UA(ua))
		realCli.ImportCredential(cr)
		return &testClientWrapper{
			Pan115Client: realCli,
			downloadFn: func(pickCode, usedUA string) (*driver.DownloadInfo, error) {
				if usedUA == "" {
					t.Fatalf("expected non-empty UA passed to DownloadWithUA")
				}
				return &driver.DownloadInfo{
					FileName: "Movie.mkv",
					PickCode: pickCode,
					Url: driver.FileDownloadUrl{
						Url: "https://cdnfhnfile.115.com/dl/" + pickCode,
					},
					Header: http.Header{
						"User-Agent": []string{usedUA},
					},
				}, nil
			},
			offlineFn: func(uris []string, saveDirID string) ([]string, error) {
				offlineSavedCID = saveDirID
				return []string{"hash_abc123"}, nil
			},
		}
	}

	err := a.Configure(context.Background(), map[string]string{
		"cookie":     sample115Cookie,
		"root_path":  "/Movies",
		"offline_dir": "/Downloads",
	})
	if err != nil {
		t.Fatalf("Configure failed: %v", err)
	}

	ok, msg := a.Health(context.Background())
	if !ok || msg != "ok" {
		t.Fatalf("expected healthy ok, got ok=%v msg=%q", ok, msg)
	}

	// Page 1 of /Movies/SciFi -> resolves CID 288888, returns 2 items & HasMore=true
	page1, err := a.ListDir(context.Background(), plugin.ListDirRequest{
		Path:     "/Movies/SciFi",
		PageSize: 2,
	})
	if err != nil {
		t.Fatalf("ListDir page 1 failed: %v", err)
	}
	if len(page1.Entries) != 2 || !page1.HasMore || page1.NextCursor != "2" {
		t.Fatalf("unexpected page1 response: %+v", page1)
	}
	if !page1.Entries[0].IsDir || page1.Entries[0].FileID != "288889" {
		t.Fatalf("expected first entry to be dir with CID 288889, got %+v", page1.Entries[0])
	}
	if page1.Entries[1].IsDir || page1.Entries[1].FileID != "pc_blade_runner" {
		t.Fatalf("expected file entry FileID=PickCode, got %+v", page1.Entries[1])
	}

	// Page 2 with numeric cursor
	page2, err := a.ListDir(context.Background(), plugin.ListDirRequest{
		Path:     "/999111",
		Cursor:   page1.NextCursor,
		PageSize: 2,
	})
	if err != nil {
		t.Fatalf("ListDir page 2 failed: %v", err)
	}
	if len(page2.Entries) != 1 || page2.HasMore || page2.Entries[0].FileID != "pc_dune_2024" {
		t.Fatalf("unexpected page2 response: %+v", page2)
	}

	// GetPlayURL with pickcode + headers check
	playResp, err := a.GetPlayURL(context.Background(), plugin.GetPlayURLRequest{
		FileID: "pc_dune_2024",
	})
	if err != nil {
		t.Fatalf("GetPlayURL failed: %v", err)
	}
	if playResp.URL != "https://cdnfhnfile.115.com/dl/pc_dune_2024" {
		t.Fatalf("unexpected play URL: %q", playResp.URL)
	}
	if playResp.Mode != "proxy" || playResp.Headers["User-Agent"] != driver.UA115Browser {
		t.Fatalf("unexpected proxy/UA settings: mode=%q headers=%v", playResp.Mode, playResp.Headers)
	}

	// GetPlayURL with numeric file ID triggers GetFile lookup -> pickcode
	playByFID, err := a.GetPlayURL(context.Background(), plugin.GetPlayURLRequest{
		FileID: "5001",
	})
	if err != nil {
		t.Fatalf("GetPlayURL by numeric file_id failed: %v", err)
	}
	if playByFID.URL != "https://cdnfhnfile.115.com/dl/pc_resolved_by_fid" {
		t.Fatalf("expected numeric file_id resolved to pc_resolved_by_fid, got %q", playByFID.URL)
	}

	// L2 Search
	searchResp, err := a.Search(context.Background(), plugin.SearchRequest{
		Keyword:   "Interstellar",
		MediaType: "movie",
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(searchResp.Items) != 1 || searchResp.Items[0].ResourceID != "pc_interstellar" {
		t.Fatalf("unexpected search response: %+v", searchResp)
	}

	// L2 AddOffline + TaskStatus
	offResp, err := a.AddOffline(context.Background(), plugin.AddOfflineRequest{
		Resource: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
	})
	if err != nil {
		t.Fatalf("AddOffline failed: %v", err)
	}
	if offlineSavedCID != "288888" || offResp.TaskID != "hash_abc123" {
		t.Fatalf("unexpected AddOffline result: cid=%q resp=%+v", offlineSavedCID, offResp)
	}

	doneStatus, err := a.TaskStatus(context.Background(), plugin.TaskStatusRequest{TaskID: "hash_abc123"})
	if err != nil {
		t.Fatalf("TaskStatus done failed: %v", err)
	}
	if doneStatus.State != "completed" || doneStatus.ProgressPct != 100 {
		t.Fatalf("unexpected done status: %+v", doneStatus)
	}

	runStatus, err := a.TaskStatus(context.Background(), plugin.TaskStatusRequest{TaskID: "hash_running"})
	if err != nil {
		t.Fatalf("TaskStatus running failed: %v", err)
	}
	if runStatus.State != "running" || runStatus.ProgressPct != 42.5 {
		t.Fatalf("unexpected running status: %+v", runStatus)
	}

	if len(seenQueries) == 0 {
		t.Fatalf("expected real 115driver HTTP calls to hit mock transport")
	}
}

func TestPan115QRCodeAuthFlow(t *testing.T) {
	pollStage := 0
	mockRT := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.URL.Host == "qrcodeapi.115.com" && strings.Contains(req.URL.Path, "/token"):
			return jsonHTTPResponse(http.StatusOK, map[string]any{
				"state": 1,
				"data": map[string]any{
					"uid":    "qr_uid_001",
					"time":   1700000000,
					"sign":   "qr_sign_001",
					"qrcode": "https://115.com/scan/qr_uid_001",
				},
			}), nil

		case req.URL.Host == "qrcodeapi.115.com" && strings.Contains(req.URL.Path, "/get/status/"):
			pollStage++
			switch pollStage {
			case 1:
				return jsonHTTPResponse(http.StatusOK, map[string]any{
					"state": 1,
					"data":  map[string]any{"status": 0, "msg": "waiting"},
				}), nil
			case 2:
				return jsonHTTPResponse(http.StatusOK, map[string]any{
					"state": 1,
					"data":  map[string]any{"status": 1, "msg": "scanned"},
				}), nil
			default:
				return jsonHTTPResponse(http.StatusOK, map[string]any{
					"state": 1,
					"data":  map[string]any{"status": 2, "msg": "allowed"},
				}), nil
			}

		case req.URL.Host == "passportapi.115.com" && strings.Contains(req.URL.Path, "/login/qrcode"):
			return jsonHTTPResponse(http.StatusOK, map[string]any{
				"state": 1,
				"data": map[string]any{
					"user_id":   987654,
					"user_name": "Tester115",
					"cookie": map[string]any{
						"UID":  "987654_A1_1700000000",
						"CID":  "new_cid",
						"SEID": "new_seid",
						"KID":  "new_kid",
					},
				},
			}), nil

		case req.URL.Host == "my.115.com" && req.URL.Query().Get("ac") == "status":
			return jsonHTTPResponse(http.StatusOK, map[string]any{"state": true}), nil

		default:
			t.Fatalf("unexpected QR HTTP call: %s %s", req.Method, req.URL.String())
			return nil, nil
		}
	})

	a := newPan115Adapter()
	a.httpFactory = func(timeout ...time.Duration) *http.Client {
		return &http.Client{Transport: mockRT, Timeout: 10 * time.Second}
	}
	if err := a.Configure(context.Background(), map[string]string{}); err != nil {
		t.Fatalf("Configure empty cookie failed: %v", err)
	}

	startResp, err := a.StartQRAuth(context.Background(), plugin.QRAuthStartRequest{App: "web"})
	if err != nil {
		t.Fatalf("StartQRAuth failed: %v", err)
	}
	if startResp.SessionID != "qr_uid_001" || !strings.HasPrefix(startResp.QRCodeImage, "data:image/png;base64,") {
		t.Fatalf("unexpected StartQRAuth response: %+v", startResp)
	}

	p1, err := a.PollQRAuth(context.Background(), plugin.QRAuthPollRequest{SessionID: startResp.SessionID})
	if err != nil || p1.State != "waiting" {
		t.Fatalf("expected waiting on poll 1, got %+v err=%v", p1, err)
	}

	p2, err := a.PollQRAuth(context.Background(), plugin.QRAuthPollRequest{SessionID: startResp.SessionID})
	if err != nil || p2.State != "scanned" {
		t.Fatalf("expected scanned on poll 2, got %+v err=%v", p2, err)
	}

	p3, err := a.PollQRAuth(context.Background(), plugin.QRAuthPollRequest{SessionID: startResp.SessionID})
	if err != nil || p3.State != "confirmed" {
		t.Fatalf("expected confirmed on poll 3, got %+v err=%v", p3, err)
	}
	gotCookie := p3.ConfigUpdates["cookie"]
	if !strings.Contains(gotCookie, "UID=987654_A1_1700000000") || !strings.Contains(gotCookie, "SEID=new_seid") {
		t.Fatalf("expected valid cookie in ConfigUpdates, got %q", gotCookie)
	}

	if ok, msg := a.Health(context.Background()); !ok || msg != "ok" {
		t.Fatalf("expected Health ok immediately after QR login, got ok=%v msg=%q", ok, msg)
	}
}
