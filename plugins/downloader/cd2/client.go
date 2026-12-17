package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/wenfer/YiJie-plugins/internal/grpcweb"
	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

const cd2ServicePrefix = "/clouddrive.CloudDriveFileSrv/"

var (
	errCD2Auth     = errors.New("clouddrive2 auth invalid or expired")
	errCD2NotFound = errors.New("clouddrive2 resource not found")
)

type cd2SystemInfo struct {
	IsLogin       bool
	UserName      string
	SystemReady   bool
	SystemMessage string
	HasError      bool
}

type cd2OfflineFile struct {
	Name        string
	Size        uint64
	URL         string
	Status      int32 // 0:INIT, 1:DOWNLOADING, 2:FINISHED, 3:ERROR, 4:UNKNOWN
	InfoHash    string
	FileID      string
	AddTime     uint64
	ParentID    string
	PercentDone float64
	Peers       uint64
}

type cd2CloudAPI struct {
	Name     string
	UserName string
}

type cd2File struct {
	ID           string
	Name         string
	FullPathName string
	Size         int64
	FileType     int32 // 0:Directory, 1:File, 2:Other
	IsDirectory  bool
	CloudAPI     *cd2CloudAPI
}

func (f cd2File) isDir() bool {
	return f.IsDirectory || f.FileType == 0
}

type cd2FileOpResult struct {
	Success         bool
	ErrorMessage    string
	ResultFilePaths []string
}

type cd2Backend interface {
	GetSystemInfo(ctx context.Context) (*cd2SystemInfo, error)
	AddOfflineFiles(ctx context.Context, urls, toFolder string) (*cd2FileOpResult, error)
	ListOfflineFilesByPath(ctx context.Context, dirPath string, forceRefresh bool) ([]cd2OfflineFile, error)
	RemoveOfflineFiles(ctx context.Context, cloudName, cloudAccountID string, deleteFiles bool, infoHashes []string, dirPath string) (*cd2FileOpResult, error)
	FindFileByPath(ctx context.Context, parentPath, targetPath string) (*cd2File, error)
	GetSubFiles(ctx context.Context, dirPath string, forceRefresh bool) ([]cd2File, error)
}

type httpCD2Backend struct {
	httpCli  *http.Client
	baseURL  string
	apiToken string
	username string
	password string

	tokenMu  sync.Mutex
	jwtToken string
}

func newHTTPCD2Backend(baseURL, apiToken, username, password string) (cd2Backend, error) {
	return &httpCD2Backend{
		httpCli:  pluginv2.HTTPClientWithPermissions(cd2Manifest().Permissions, 30*time.Second),
		baseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		apiToken: strings.TrimSpace(apiToken),
		username: strings.TrimSpace(username),
		password: password,
	}, nil
}

func (b *httpCD2Backend) ensureToken(ctx context.Context, forceRefresh bool) (string, error) {
	if b.apiToken != "" {
		return b.apiToken, nil
	}
	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()

	if !forceRefresh && b.jwtToken != "" {
		return b.jwtToken, nil
	}
	if b.username == "" || b.password == "" {
		return "", nil
	}

	reqBytes := encodeGetTokenReq(b.username, b.password)
	respBytes, err := grpcweb.CallUnary(ctx, b.httpCli, b.baseURL+cd2ServicePrefix+"GetToken", nil, reqBytes)
	if err != nil {
		return "", classifyCD2GRPCError(err)
	}
	ok, errMsg, tok := decodeJWTToken(respBytes)
	if !ok || strings.TrimSpace(tok) == "" {
		return "", fmt.Errorf("%w: %s", errCD2Auth, strings.TrimSpace(errMsg))
	}
	b.jwtToken = strings.TrimSpace(tok)
	return b.jwtToken, nil
}

func (b *httpCD2Backend) callUnary(ctx context.Context, method string, reqPayload []byte) ([]byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.ensureToken(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		var headers map[string]string
		if tok != "" {
			headers = map[string]string{"Authorization": "Bearer " + tok}
		}
		respBytes, err := grpcweb.CallUnary(ctx, b.httpCli, b.baseURL+cd2ServicePrefix+method, headers, reqPayload)
		if err != nil {
			classified := classifyCD2GRPCError(err)
			if errors.Is(classified, errCD2Auth) && attempt == 0 && b.apiToken == "" && b.username != "" && b.password != "" {
				continue
			}
			return nil, classified
		}
		return respBytes, nil
	}
	return nil, errCD2Auth
}

func (b *httpCD2Backend) callStream(ctx context.Context, method string, reqPayload []byte) ([][]byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.ensureToken(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		var headers map[string]string
		if tok != "" {
			headers = map[string]string{"Authorization": "Bearer " + tok}
		}
		msgs, err := grpcweb.CallServerStream(ctx, b.httpCli, b.baseURL+cd2ServicePrefix+method, headers, reqPayload)
		if err != nil {
			classified := classifyCD2GRPCError(err)
			if errors.Is(classified, errCD2Auth) && attempt == 0 && b.apiToken == "" && b.username != "" && b.password != "" {
				continue
			}
			return nil, classified
		}
		return msgs, nil
	}
	return nil, errCD2Auth
}

func (b *httpCD2Backend) GetSystemInfo(ctx context.Context) (*cd2SystemInfo, error) {
	respBytes, err := b.callUnary(ctx, "GetSystemInfo", nil)
	if err != nil {
		return nil, err
	}
	info := decodeSystemInfo(respBytes)
	return &info, nil
}

func (b *httpCD2Backend) AddOfflineFiles(ctx context.Context, urls, toFolder string) (*cd2FileOpResult, error) {
	respBytes, err := b.callUnary(ctx, "AddOfflineFiles", encodeAddOfflineFilesReq(urls, toFolder))
	if err != nil {
		return nil, err
	}
	res := decodeFileOpResult(respBytes)
	return &res, nil
}

func (b *httpCD2Backend) ListOfflineFilesByPath(ctx context.Context, dirPath string, forceRefresh bool) ([]cd2OfflineFile, error) {
	respBytes, err := b.callUnary(ctx, "ListOfflineFilesByPath", encodeFileRequest(dirPath, forceRefresh))
	if err != nil {
		return nil, err
	}
	return decodeOfflineFileListResult(respBytes), nil
}

func (b *httpCD2Backend) RemoveOfflineFiles(ctx context.Context, cloudName, cloudAccountID string, deleteFiles bool, infoHashes []string, dirPath string) (*cd2FileOpResult, error) {
	respBytes, err := b.callUnary(ctx, "RemoveOfflineFiles", encodeRemoveOfflineFilesReq(cloudName, cloudAccountID, deleteFiles, infoHashes, dirPath))
	if err != nil {
		return nil, err
	}
	res := decodeFileOpResult(respBytes)
	return &res, nil
}

func (b *httpCD2Backend) FindFileByPath(ctx context.Context, parentPath, targetPath string) (*cd2File, error) {
	respBytes, err := b.callUnary(ctx, "FindFileByPath", encodeFindFileByPathReq(parentPath, targetPath))
	if err != nil {
		return nil, err
	}
	if len(respBytes) == 0 {
		return nil, errCD2NotFound
	}
	f := decodeCloudDriveFile(respBytes)
	return &f, nil
}

func (b *httpCD2Backend) GetSubFiles(ctx context.Context, dirPath string, forceRefresh bool) ([]cd2File, error) {
	msgs, err := b.callStream(ctx, "GetSubFiles", encodeListSubFileReq(dirPath, forceRefresh))
	if err != nil {
		return nil, err
	}
	var out []cd2File
	for _, m := range msgs {
		out = append(out, decodeSubFilesReply(m)...)
	}
	return out, nil
}

func classifyCD2GRPCError(err error) error {
	var se *grpcweb.StatusError
	if !errors.As(err, &se) {
		return err
	}
	switch se.Code {
	case 16: // Unauthenticated
		return fmt.Errorf("%w: %s", errCD2Auth, se.Message)
	case 5: // NotFound
		return fmt.Errorf("%w: %s", errCD2NotFound, se.Message)
	default:
		low := strings.ToLower(se.Message)
		if strings.Contains(low, "token") || strings.Contains(low, "unauthenticated") || strings.Contains(low, "login") {
			return fmt.Errorf("%w: %s", errCD2Auth, se.Message)
		}
		if strings.Contains(low, "not found") {
			return fmt.Errorf("%w: %s", errCD2NotFound, se.Message)
		}
		return err
	}
}

// -----------------------------------------------------------------------------
// Protobuf Wire Encoders / Decoders (matching clouddrive.proto)
// -----------------------------------------------------------------------------

func appendStringField(b []byte, num protowire.Number, v string) []byte {
	if v == "" {
		return b
	}
	b = protowire.AppendTag(b, num, protowire.BytesType)
	return protowire.AppendString(b, v)
}

func appendBoolField(b []byte, num protowire.Number, v bool) []byte {
	if !v {
		return b
	}
	b = protowire.AppendTag(b, num, protowire.VarintType)
	return protowire.AppendVarint(b, 1)
}

func consumeField(b []byte) (protowire.Number, protowire.Type, uint64, []byte, int, error) {
	num, typ, n := protowire.ConsumeTag(b)
	if n < 0 {
		return 0, 0, 0, nil, 0, protowire.ParseError(n)
	}
	rest := b[n:]
	switch typ {
	case protowire.VarintType:
		v, m := protowire.ConsumeVarint(rest)
		if m < 0 {
			return 0, 0, 0, nil, 0, protowire.ParseError(m)
		}
		return num, typ, v, nil, n + m, nil
	case protowire.Fixed64Type:
		v, m := protowire.ConsumeFixed64(rest)
		if m < 0 {
			return 0, 0, 0, nil, 0, protowire.ParseError(m)
		}
		return num, typ, v, nil, n + m, nil
	case protowire.BytesType:
		v, m := protowire.ConsumeBytes(rest)
		if m < 0 {
			return 0, 0, 0, nil, 0, protowire.ParseError(m)
		}
		return num, typ, 0, v, n + m, nil
	default:
		m := protowire.ConsumeFieldValue(num, typ, rest)
		if m < 0 {
			return 0, 0, 0, nil, 0, protowire.ParseError(m)
		}
		return num, typ, 0, nil, n + m, nil
	}
}

func encodeGetTokenReq(userName, password string) []byte {
	var b []byte
	b = appendStringField(b, 1, userName)
	b = appendStringField(b, 2, password)
	return b
}

func decodeJWTToken(b []byte) (success bool, errMsg, token string) {
	for len(b) > 0 {
		num, typ, u, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			success = u != 0
		case num == 2 && typ == protowire.BytesType:
			errMsg = string(data)
		case num == 3 && typ == protowire.BytesType:
			token = string(data)
		}
	}
	return success, errMsg, token
}

func decodeSystemInfo(b []byte) cd2SystemInfo {
	var info cd2SystemInfo
	for len(b) > 0 {
		num, typ, u, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			info.IsLogin = u != 0
		case num == 2 && typ == protowire.BytesType:
			info.UserName = string(data)
		case num == 3 && typ == protowire.VarintType:
			info.SystemReady = u != 0
		case num == 4 && typ == protowire.BytesType:
			info.SystemMessage = string(data)
		case num == 5 && typ == protowire.VarintType:
			info.HasError = u != 0
		}
	}
	return info
}

func encodeAddOfflineFilesReq(urls, toFolder string) []byte {
	var b []byte
	b = appendStringField(b, 1, urls)
	b = appendStringField(b, 2, toFolder)
	return b
}

func decodeFileOpResult(b []byte) cd2FileOpResult {
	var r cd2FileOpResult
	for len(b) > 0 {
		num, typ, u, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			r.Success = u != 0
		case num == 2 && typ == protowire.BytesType:
			r.ErrorMessage = string(data)
		case num == 3 && typ == protowire.BytesType:
			r.ResultFilePaths = append(r.ResultFilePaths, string(data))
		}
	}
	return r
}

func encodeFileRequest(dirPath string, forceRefresh bool) []byte {
	var b []byte
	b = appendStringField(b, 1, dirPath)
	b = appendBoolField(b, 2, forceRefresh)
	return b
}

func decodeOfflineFileListResult(b []byte) []cd2OfflineFile {
	var out []cd2OfflineFile
	for len(b) > 0 {
		num, typ, _, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		if num == 1 && typ == protowire.BytesType {
			out = append(out, decodeOfflineFile(data))
		}
	}
	return out
}

func decodeOfflineFile(b []byte) cd2OfflineFile {
	var f cd2OfflineFile
	for len(b) > 0 {
		num, typ, u, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			f.Name = string(data)
		case num == 2 && typ == protowire.VarintType:
			f.Size = u
		case num == 3 && typ == protowire.BytesType:
			f.URL = string(data)
		case num == 4 && typ == protowire.VarintType:
			f.Status = int32(u)
		case num == 5 && typ == protowire.BytesType:
			f.InfoHash = string(data)
		case num == 6 && typ == protowire.BytesType:
			f.FileID = string(data)
		case num == 7 && typ == protowire.VarintType:
			f.AddTime = u
		case num == 8 && typ == protowire.BytesType:
			f.ParentID = string(data)
		case num == 9 && typ == protowire.Fixed64Type:
			f.PercentDone = math.Float64frombits(u)
		case num == 10 && typ == protowire.VarintType:
			f.Peers = u
		}
	}
	return f
}

func encodeRemoveOfflineFilesReq(cloudName, cloudAccountID string, deleteFiles bool, infoHashes []string, dirPath string) []byte {
	var b []byte
	b = appendStringField(b, 1, cloudName)
	b = appendStringField(b, 2, cloudAccountID)
	b = appendBoolField(b, 3, deleteFiles)
	for _, h := range infoHashes {
		b = appendStringField(b, 4, h)
	}
	b = appendStringField(b, 5, dirPath)
	return b
}

func encodeFindFileByPathReq(parentPath, targetPath string) []byte {
	var b []byte
	b = appendStringField(b, 1, parentPath)
	b = appendStringField(b, 2, targetPath)
	return b
}

func encodeListSubFileReq(dirPath string, forceRefresh bool) []byte {
	var b []byte
	b = appendStringField(b, 1, dirPath)
	b = appendBoolField(b, 2, forceRefresh)
	return b
}

func decodeSubFilesReply(b []byte) []cd2File {
	var out []cd2File
	for len(b) > 0 {
		num, typ, _, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		if num == 1 && typ == protowire.BytesType {
			out = append(out, decodeCloudDriveFile(data))
		}
	}
	return out
}

func decodeCloudDriveFile(b []byte) cd2File {
	var f cd2File
	for len(b) > 0 {
		num, typ, u, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			f.ID = string(data)
		case num == 2 && typ == protowire.BytesType:
			f.Name = string(data)
		case num == 3 && typ == protowire.BytesType:
			f.FullPathName = string(data)
		case num == 4 && typ == protowire.VarintType:
			f.Size = int64(u)
		case num == 5 && typ == protowire.VarintType:
			f.FileType = int32(u)
		case num == 9 && typ == protowire.BytesType:
			api := decodeCloudAPI(data)
			f.CloudAPI = &api
		case num == 30 && typ == protowire.VarintType:
			f.IsDirectory = u != 0
		}
	}
	return f
}

func decodeCloudAPI(b []byte) cd2CloudAPI {
	var api cd2CloudAPI
	for len(b) > 0 {
		num, typ, _, data, n, err := consumeField(b)
		if err != nil {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			api.Name = string(data)
		case num == 2 && typ == protowire.BytesType:
			api.UserName = string(data)
		}
	}
	return api
}
