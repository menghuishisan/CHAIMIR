package teaching

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"image"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/httpx"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/redis"
	"chaimir/internal/platform/response"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/upload"
	"chaimir/pkg/jsonvalue"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

func TestAssignmentLatePenaltyNumericRoundTrip(t *testing.T) {
	for _, value := range []float64{0, 12.125, 0.0000001, 1000000, 2147483647} {
		kind, number, err := (AssignmentLatePenalty{Points: &value}).storage()
		if err != nil {
			t.Fatalf("store points %g: %v", value, err)
		}
		penalty, err := assignmentLatePenaltyFromStorage(kind, number)
		if err != nil || penalty.Points == nil || *penalty.Points != value || penalty.Percent != nil {
			t.Fatalf("read points %g: %+v, %v", value, penalty, err)
		}
	}
}

func TestLateStatusUsesThePersistedSubmissionTime(t *testing.T) {
	due := time.Date(2026, time.December, 11, 12, 0, 0, 0, time.UTC)
	assignment := Assignment{DueAt: due, LatePolicy: LatePolicyReject}

	late, err := applyLatePolicy(assignment, due)
	if err != nil || late {
		t.Fatalf("submission exactly at the deadline must be accepted as on time: late=%t err=%v", late, err)
	}

	submittedAt := due.Add(time.Nanosecond)
	late, err = applyLatePolicy(assignment, submittedAt)
	if err == nil || !late {
		t.Fatalf("submission after the deadline must be rejected as late: late=%t err=%v", late, err)
	}

}

func TestSubmissionSourceRequiresCanonicalSubmissionAndSequence(t *testing.T) {
	sub, seq, ok := parseSubmissionItemSource("teaching:2026:submission-item:123-456")
	if !ok || sub != 123 || seq != 456 {
		t.Fatal("canonical source lost native identity")
	}
	for _, source := range []string{"teaching:2026:submission-item:0123-456", "teaching:2026:submission-item:123-0", "teaching:2026:submission-item:123-2147483648", "teaching:2026:submission-item:123-456 ", "teaching:2026:submission-item:123-456-789", "teaching:2026:other:123-456", "teaching:+026:submission-item:123-456"} {
		if _, _, ok := parseSubmissionItemSource(source); ok {
			t.Fatalf("invalid source accepted: %q", source)
		}
	}
}

func TestCourseIDJSON(t *testing.T) {
	for _, value := range []ids.ID{1, 9007199254740993, 9223372036854775807} {
		encoded, err := json.Marshal(value)
		if err != nil || string(encoded) != strconv.Quote(value.String()) {
			t.Fatalf("encode %d: %s, %v", value, encoded, err)
		}
		encodedV2, err := jsonv2.Marshal(value)
		if err != nil || !bytes.Equal(encodedV2, encoded) {
			t.Fatalf("encode json/v2 %d: %s, %v", value, encodedV2, err)
		}
		var decoded ids.ID
		if err := jsonvalue.DecodeKnownFields(encoded, &decoded); err != nil || decoded != value {
			t.Fatalf("decode %s: %d, %v", encoded, decoded, err)
		}
	}
	for _, raw := range []string{`null`, `1`, `""`, `"0"`, `"01"`, `"+1"`, `"-1"`, `"1_0"`, `"1 "`, `"9223372036854775808"`} {
		var id ids.ID
		if err := jsonvalue.DecodeKnownFields([]byte(raw), &id); err == nil {
			t.Errorf("accepted invalid ID %s", raw)
		}
	}
	if _, err := json.Marshal(ids.ID(0)); err == nil {
		t.Error("encoded zero ID")
	}
	if _, err := jsonv2.Marshal(ids.ID(0)); err == nil {
		t.Error("json/v2 encoded zero ID")
	}
}

func TestTeachingHTTPBinding(t *testing.T) {
	router := gin.New()
	router.Use(response.TraceMiddleware(), response.RecoveryMiddleware(), httpx.RequestBodyLimitMiddleware(256, 1024))
	var accepted atomic.Int32
	router.POST("/courses", func(c *gin.Context) {
		var req CourseRequest
		if !httpx.BindJSONWithError(c, &req, apperr.ErrTeachingCourseInvalid) {
			return
		}
		accepted.Add(1)
		response.OK(c, req.SemesterID)
	})
	router.POST("/draft", func(c *gin.Context) {
		var req DraftRequest
		if !httpx.BindJSON(c, &req) {
			return
		}
		accepted.Add(1)
		response.OK(c, req.Content["n"])
	})
	router.POST("/panic", func(*gin.Context) { panic("private-error-detail") })
	server := httptest.NewServer(router)
	defer server.Close()
	const id = `"9223372036854775807"`
	const course = `{"semester_id":` + id + `,"schedule":[{"weekday":1,"period":"上午"}]}`
	for _, tc := range []struct {
		name, path, body string
		failure          *apperr.Error
		want             any
	}{
		{"canonical id", "/courses", course, nil, "9223372036854775807"},
		{"precise draft", "/draft", `{"content":{"n":9007199254740993}}`, nil, json.Number("9007199254740993")},
		{"nested duplicate", "/draft", `{"content":{"n":1,"n":2}}`, apperr.ErrRequestBodyInvalid, nil},
		{"duplicate", "/courses", `{"semester_id":"2","semester_id":"3"}`, apperr.ErrTeachingCourseInvalid, nil},
		{"case", "/courses", `{"Semester_ID":"2"}`, apperr.ErrTeachingCourseInvalid, nil},
		{"unknown", "/courses", `{"schedule":[{"weekday":2,"period":"1","other":true}]}`, apperr.ErrTeachingCourseInvalid, nil},
		{"number id", "/courses", `{"semester_id":2}`, apperr.ErrTeachingCourseInvalid, nil},
		{"null id", "/courses", `{"semester_id":null}`, apperr.ErrTeachingCourseInvalid, nil},
		{"invalid id", "/courses", `{"semester_id":"02"}`, apperr.ErrTeachingCourseInvalid, nil},
		{"trailing", "/courses", course + ` {}`, apperr.ErrTeachingCourseInvalid, nil},
		{"invalid utf8", "/courses", `{"name":"` + string([]byte{255}) + `"}`, apperr.ErrTeachingCourseInvalid, nil},
		{"size", "/courses", course + strings.Repeat(" ", 257), apperr.ErrTeachingCourseInvalid, nil},
		{"empty", "/courses", "", apperr.ErrTeachingCourseInvalid, nil},
		{"null", "/courses", "null", apperr.ErrTeachingCourseInvalid, nil},
		{"panic", "/panic", "", apperr.ErrPanicRecovered, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := accepted.Load()
			res, err := server.Client().Post(server.URL+tc.path, "application/json", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			var envelope response.Envelope
			if err := jsonvalue.DecodeKnownFields(body, &envelope); err != nil {
				t.Fatal(err)
			}
			code, delta := apperr.CodeOK, int32(1)
			if tc.failure != nil {
				code, delta = tc.failure.UserCode(), 0
			}
			if envelope.Code != code || envelope.TraceID == "" || envelope.TraceID != res.Header.Get(response.TraceHeader) || accepted.Load() != before+delta || envelope.Data != tc.want || bytes.Contains(body, []byte("private-error-detail")) {
				t.Fatalf("invalid response or side effects: %s", body)
			}
		})
	}
	for _, tc := range []struct {
		media string
		code  string
	}{
		{"Application/JSON; charset=utf-8", apperr.CodeOK},
		{"text/plain", apperr.ErrTeachingCourseInvalid.UserCode()},
		{"", apperr.ErrTeachingCourseInvalid.UserCode()},
	} {
		before := accepted.Load()
		res, err := server.Client().Post(server.URL+"/courses", tc.media, strings.NewReader(course))
		if err != nil {
			t.Fatal(err)
		}
		var envelope response.Envelope
		err = json.NewDecoder(res.Body).Decode(&envelope)
		res.Body.Close()
		if err != nil || envelope.Code != tc.code || (accepted.Load() > before) != (tc.code == apperr.CodeOK) {
			t.Fatalf("media type %q: code %s, err %v", tc.media, envelope.Code, err)
		}
	}
}

func TestCourseCoverMultipartBinding(t *testing.T) {
	router := gin.New()
	router.MaxMultipartMemory = 1 // exercise net/http's temporary-file path
	router.Use(httpx.RequestBodyLimitMiddleware(32, 4096))
	router.POST("/cover", func(c *gin.Context) {
		file, ok := httpx.BindFile(c, 4, httpx.FileErrors{Invalid: apperr.ErrTeachingCourseCoverInvalid, TooLarge: apperr.ErrTeachingCourseCoverTooLarge})
		if ok {
			response.OK(c, []string{file.FileName, file.ContentType, string(file.Content)})
		}
	})
	server := httptest.NewServer(router)
	defer server.Close()
	for _, tc := range []struct {
		name  string
		files []string
		code  string
	}{
		{"exact limit", []string{"abcd"}, apperr.CodeOK},
		{"empty", []string{""}, apperr.ErrTeachingCourseCoverInvalid.UserCode()},
		{"over limit", []string{"abcde"}, apperr.ErrTeachingCourseCoverTooLarge.UserCode()},
		{"missing", nil, apperr.ErrTeachingCourseCoverInvalid.UserCode()},
		{"two files", []string{"a", "b"}, apperr.ErrTeachingCourseCoverInvalid.UserCode()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var form bytes.Buffer
			writer := multipart.NewWriter(&form)
			for _, value := range tc.files {
				part, err := writer.CreateFormFile("file", "封面.png")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(part, value); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			res, err := server.Client().Post(server.URL+"/cover", writer.FormDataContentType(), &form)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			var reply struct {
				Code string
				Data []string
			}
			if err := json.NewDecoder(res.Body).Decode(&reply); err != nil || reply.Code != tc.code {
				t.Fatalf("binding: %+v, %v", reply, err)
			}
			if tc.code == apperr.CodeOK && !slices.Equal(reply.Data, []string{"封面.png", "application/octet-stream", "abcd"}) {
				t.Fatalf("file changed: %q", reply.Data)
			}
		})
	}
}

func TestCourseFilePlanning(t *testing.T) {
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	webm := []byte{0x1a, 0x45, 0xdf, 0xa3, 0x9f, 0x42, 0x82, 0x84, 'w', 'e', 'b', 'm'}
	for _, tc := range []struct {
		name, mime string
		data       []byte
		valid      bool
	}{
		{"cover.png", "image/png", imageData.Bytes(), true},
		{"bad.png", "image/png", []byte("%PDF-1.7"), false},
		{"bad.jpg", "image/jpeg", imageData.Bytes(), false},
		{"lesson.webm", "video/webm", webm, true},
		{"fake.mp4", "video/mp4", []byte("0000ftypjunk"), false},
		{"lesson.pdf", "application/pdf", []byte("%PDF-1.7"), true},
		{"data.csv", "text/csv", append(bytes.Repeat([]byte{'a'}, 600), 0), false},
		{"", "text/plain", []byte("empty name"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := (storage.Service{}).PlanUpload(t.Context(), storage.PlanUploadRequest{
				TenantID: 7, AccountID: 9, Module: teachingModuleName, ResourceType: lessonMaterialResourceType,
				ResourceID: "11", ExpectedBucket: "attachments", FileName: tc.name, ContentType: tc.mime,
				Content: tc.data, MaxBytes: 1024, KindValidator: upload.CourseMaterialKindValid,
			})
			if tc.valid {
				if err != nil || plan.FileName != tc.name || plan.Size != int64(len(tc.data)) || plan.ContentType != tc.mime {
					t.Fatalf("plan=%+v err=%v", plan, err)
				}
			} else if !errors.Is(err, upload.ErrInvalidFile) || plan.ObjectRef != "" {
				t.Fatalf("invalid material: plan=%+v err=%v", plan, err)
			}
		})
	}
}

type materialReader struct {
	*bytes.Reader
	closed *atomic.Int32
}

func (r materialReader) Close() error { r.closed.Add(1); return nil }

type materialStore struct {
	opens  atomic.Int32
	closed atomic.Int32
	delay  time.Duration
	fail   atomic.Bool
}

func (m *materialStore) OpenDownload(_ context.Context, bucket, key string) (io.ReadSeekCloser, int64, string, error) {
	m.opens.Add(1)
	if m.fail.Load() || bucket != "attachments" || key != "7/teaching/material/11/课程资料.txt" {
		return nil, 0, "", errors.New("unavailable")
	}
	time.Sleep(m.delay)
	return materialReader{bytes.NewReader([]byte("0123456789")), &m.closed}, 10, "text/plain", nil
}

type materialSessions struct{}

func (materialSessions) ValidateAccessSession(_ context.Context, id auth.SessionIdentity) error {
	if id.SessionID != 13 || id.Path != storage.DownloadCookiePath+"/download" {
		return apperr.ErrUnauthorized
	}
	return nil
}

func TestLessonMaterialDownload(t *testing.T) {
	server := miniredis.RunT(t)
	port, err := strconv.Atoi(server.Port())
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := redis.New(t.Context(), config.RedisConfig{Host: server.Host(), Port: port, PingTimeoutSeconds: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	cfg := config.AuthConfig{JWTSigningKey: "test-only-access-signing-key", HMACKey: "test-only-file-signing-key", JWTIssuer: "test", AccessTTLMin: 1}
	files, err := storage.NewServiceFromConfig(cfg, config.ObjectStorageConfig{DownloadGrantTTLSeconds: 120, StreamGrantTTLSeconds: 60}, config.UploadConfig{VirusScanMaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	manager := auth.NewManager(cfg)
	manager.SetSessionValidator(materialSessions{})
	router := gin.New()
	objects := &materialStore{}
	downloads, err := files.NewDownloadService(objects, consumer)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.RegisterDownloadRoutes(router, downloads, manager); err != nil {
		t.Fatal(err)
	}
	grantReq := storage.IssueDownloadGrantRequest{
		TenantID: 7, ResourceTenantID: 7, AccountID: 9, Module: teachingModuleName,
		ResourceType: lessonMaterialResourceType, ResourceID: "11", ObjectRef: "s3://attachments/7/teaching/material/11/课程资料.txt",
	}
	token, grant, err := files.IssueDownloadGrant(grantReq)
	if err != nil || grant.Mode != storage.DownloadModeDownload {
		t.Fatalf("issue grant: %v", err)
	}
	second, _, err := files.IssueDownloadGrant(grantReq)
	if err != nil || second == token {
		t.Fatalf("independent material grant: %v", err)
	}
	request := func(t *testing.T, tenant, account int64, token, byteRange string, want *apperr.Error) {
		t.Helper()
		access, err := manager.IssueAccess(tenant, account, 13, false)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, storage.DownloadCookiePath+"/download?token="+url.QueryEscape(token), nil)
		req.Header.Set("Authorization", "Bearer "+access)
		if byteRange != "" {
			req.Header.Set("Range", byteRange)
		}
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		if want != nil {
			var envelope response.Envelope
			if err := jsonvalue.Decode(out.Body.Bytes(), &envelope); err != nil || envelope.Code != want.UserCode() {
				t.Fatalf("expected %s, got %s", want.UserCode(), out.Body)
			}
			return
		}
		status, body, disposition := http.StatusOK, "0123456789", "attachment"
		if byteRange != "" {
			status, body, disposition = http.StatusPartialContent, "2345", "inline"
		}
		kind, params, err := mime.ParseMediaType(out.Header().Get("Content-Disposition"))
		if err != nil || kind != disposition || params["filename"] != "课程资料.txt" || out.Header().Get("X-Content-Type-Options") != "nosniff" || out.Header().Get("Content-Type") != "text/plain" {
			t.Fatalf("download headers: %v, %v", out.Header(), err)
		}
		if out.Code != status || out.Body.String() != body {
			t.Fatalf("download %d %s", out.Code, out.Body)
		}
	}
	request(t, 8, 9, token, "", apperr.ErrCrossTenant)
	request(t, 7, 8, token, "", apperr.ErrForbidden)
	request(t, 7, 9, token+"!", "", apperr.ErrDownloadGrantInvalid)
	if objects.opens.Load() != 0 || len(server.Keys()) != 0 {
		t.Fatal("invalid grant reached storage")
	}
	objects.fail.Store(true)
	request(t, 7, 9, token, "", apperr.ErrDownloadObjectUnavailable)
	if len(server.Keys()) != 0 {
		t.Fatal("failed open consumed grant")
	}
	objects.fail.Store(false)
	request(t, 7, 9, token, "", nil)
	request(t, 7, 9, token, "", apperr.ErrDownloadGrantConsumed)
	request(t, 7, 9, second, "", nil)
	request(t, 7, 9, second, "", apperr.ErrDownloadGrantConsumed)
	key := []byte(cfg.HMACKey)
	signed, err := jwt.Parse(token, func(*jwt.Token) (any, error) { return key, nil }, jwt.WithValidMethods([]string{"HS256"}))
	if err != nil {
		t.Fatal(err)
	}
	signed.Header["kid"] = "same-grant"
	resign := func() string {
		t.Helper()
		value, err := signed.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	request(t, 7, 9, resign(), "", apperr.ErrDownloadGrantConsumed)
	delete(signed.Claims.(jwt.MapClaims), "jti")
	request(t, 7, 9, resign(), "", apperr.ErrDownloadGrantInvalid)
	grantReq.Mode = storage.DownloadModeStream
	stream, streamGrant, err := files.IssueDownloadGrant(grantReq)
	if err != nil || !streamGrant.ExpiresAt.Before(grant.ExpiresAt) {
		t.Fatalf("stream lifetime: %v", err)
	}
	for range 2 {
		request(t, 7, 9, stream, "bytes=2-5", nil)
	}
	if objects.closed.Load() != objects.opens.Load()-1 {
		t.Fatalf("download handles opened=%d closed=%d (one open failed)", objects.opens.Load(), objects.closed.Load())
	}
	synctest.Test(t, func(t *testing.T) {
		token, _, err := files.IssueDownloadGrant(grantReq)
		if err != nil {
			t.Fatal(err)
		}
		objects.delay = time.Minute
		defer func() { objects.delay = 0 }()
		closed := objects.closed.Load()
		request(t, 7, 9, token, "bytes=2-5", apperr.ErrDownloadGrantInvalid)
		if objects.closed.Load() != closed+1 {
			t.Fatal("expired stream was not closed")
		}
	})
	grantReq.ResourceTenantID = 8
	if _, _, err := files.IssueDownloadGrant(grantReq); err == nil {
		t.Fatal("accepted another tenant's object prefix")
	}
}

type materialScanner struct{ calls int }

func (s *materialScanner) Scan(context.Context, upload.ScanRequest) (upload.ScanResult, error) {
	s.calls++
	return upload.ScanResult{Verdict: upload.VerdictClean}, nil
}

func TestMaterialScanAfterResourceValidation(t *testing.T) {
	scanner := &materialScanner{}
	files := storage.Service{Scanner: scanner, VirusScanMaxBytes: 1024}
	req := storage.PlanUploadRequest{
		TenantID: 7, AccountID: 9, Module: teachingModuleName, ResourceType: lessonMaterialResourceType, ResourceID: "11",
		ExpectedBucket: "attachments", FileName: "index.txt", ContentType: "text/plain", Content: []byte("index"),
		KindValidator: upload.CourseMaterialKindValid, MaxBytes: 1024, ScanPolicy: upload.ScanPolicy{Required: true},
	}
	req.NestedResourceIDs = []string{".."}
	if _, err := files.PlanUpload(t.Context(), req); err == nil || scanner.calls != 0 {
		t.Fatalf("invalid path: calls=%d err=%v", scanner.calls, err)
	}
	req.NestedResourceIDs = []string{"22"}
	if _, err := files.PlanUpload(t.Context(), req); err != nil || scanner.calls != 1 {
		t.Fatalf("valid path: calls=%d err=%v", scanner.calls, err)
	}
}

func TestMaterialScanProtocolBounds(t *testing.T) {
	const blockSize = 32 * 1024
	content := append(bytes.Repeat([]byte{'a'}, blockSize), 'b', 'c')
	wire := binary.BigEndian.AppendUint32([]byte("zINSTREAM\x00"), blockSize)
	wire = append(wire, content[:blockSize]...)
	wire = binary.BigEndian.AppendUint32(wire, 2)
	wire = append(wire, 'b', 'c')
	wire = binary.BigEndian.AppendUint32(wire, 0)
	signature := strings.Repeat("x", 4096-len("stream:  FOUND\x00"))
	interrupted := errors.New("material upload canceled")
	for _, tc := range []struct {
		name, reply string
		wantErr     error
	}{
		{"complete maximum reply", "stream: " + signature + " FOUND\x00", nil},
		{"over limit", "stream: " + signature + "x FOUND\x00", nil},
		{"truncated clean reply", "stream: OK", io.EOF},
		{"cancel after upload", "", interrupted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			deadline := time.Now().Add(5 * time.Second)
			if err := listener.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			scanner, err := upload.NewClamAVScanner("tcp", listener.Addr().String(), 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			var result upload.ScanResult
			done := make(chan error, 1)
			go func() {
				var scanErr error
				result, scanErr = scanner.Scan(ctx, upload.ScanRequest{Content: content})
				done <- scanErr
			}()
			conn, err := listener.AcceptTCP()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(wire))
			if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, wire) {
				t.Fatalf("invalid material scan framing: %v", err)
			}
			if tc.wantErr == interrupted {
				cancel(interrupted)
			} else {
				if _, err := io.WriteString(conn, tc.reply); err != nil {
					t.Fatal(err)
				}
				// 仅截断场景需要 EOF。超限时客户端会主动断开，服务端再半关闭可能收到连接重置。
				if tc.wantErr == io.EOF {
					if err := conn.CloseWrite(); err != nil {
						t.Fatal(err)
					}
				}
			}
			err = <-done
			switch {
			case tc.wantErr != nil && !errors.Is(err, tc.wantErr):
				t.Fatalf("scan error = %v, want %v", err, tc.wantErr)
			case len(tc.reply) > 4096 && err == nil:
				t.Fatal("oversized scan reply accepted")
			case len(tc.reply) == 4096 && (err != nil || result.Verdict != upload.VerdictInfected || result.Signature != signature):
				t.Fatalf("complete maximum reply lost its verdict: %v", err)
			}
		})
	}
}
