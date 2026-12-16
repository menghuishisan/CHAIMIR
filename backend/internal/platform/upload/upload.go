package upload

import (
	"errors"
	"io"
	"io/fs"
	"math"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strings"
)

// ErrInvalidFile 标记文件本身未通过统一校验,由业务模块映射用户提示并保留内部原因链。
var ErrInvalidFile = errors.New("上传文件校验未通过")

// File 是已读取的文件，ContentType 来自声明，业务仍须校验实际内容。
type File struct {
	FileName    string
	ContentType string
	Content     []byte
}

// SizeResult 是上传大小校验的通用结果,由调用模块映射为自己的错误码。
type SizeResult int

const (
	// SizeOK 表示上传大小在允许范围内。
	SizeOK SizeResult = iota
	// SizeEmpty 表示上传内容为空。
	SizeEmpty
	// SizeTooLarge 表示上传内容超过配置上限。
	SizeTooLarge
)

// FileKind 是基础层可识别的通用上传文件类型。
type FileKind int

const (
	// KindInvalid 表示扩展名、MIME 或魔数不匹配。
	KindInvalid FileKind = iota
	// KindCSV 表示普通 CSV 文本。
	KindCSV
	// KindXLSX 表示 Office OpenXML 工作簿。
	KindXLSX
)

// XLSXContentType 是 Office OpenXML 工作簿的标准 MIME。
const XLSXContentType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

// CheckSize 校验上传大小,只返回通用原因,不绑定任何业务模块错误码。
func CheckSize(size, maxBytes int64) SizeResult {
	if size <= 0 {
		return SizeEmpty
	}
	if maxBytes > 0 && size > maxBytes {
		return SizeTooLarge
	}
	return SizeOK
}

// ReadBounded 最多读取上限及一个探测字节；最大 int64 上限不再增加，避免溢出。
func ReadBounded(r io.Reader, maxBytes int64) ([]byte, SizeResult, error) {
	if r == nil {
		return nil, SizeEmpty, nil
	}
	if maxBytes <= 0 {
		return nil, SizeTooLarge, nil
	}
	limit := maxBytes
	if limit < math.MaxInt64 {
		limit++
	}
	data, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, SizeOK, err
	}
	return data, CheckSize(int64(len(data)), maxBytes), nil
}

// CSVOrXLSXKind 校验 CSV/XLSX 的扩展名、声明 MIME 与内容签名是否一致。
func CSVOrXLSXKind(fileName, contentType string, content []byte) FileKind {
	declared, _, err := mime.ParseMediaType(contentType)
	if err != nil && strings.TrimSpace(contentType) != "" {
		return KindInvalid
	}
	ext := strings.ToLower(filepath.Ext(fileName))
	detected := http.DetectContentType(content)
	switch ext {
	case ".csv":
		// Chromium/Firefox 在本地选择器上传部分纯文本文件时可能省略
		// 文件级 Content-Type,或声明为通用 octet-stream。此时必须靠
		// 扩展名与文本内容签名共同兜底,不能把合法 CSV 误判为不支持。
		if (declared != "" && declared != "application/octet-stream" && !allowedCSVContentType(declared)) || !looksLikeText(content) {
			return KindInvalid
		}
		return KindCSV
	case ".xlsx":
		if declared != XLSXContentType || detected != "application/zip" {
			return KindInvalid
		}
		return KindXLSX
	default:
		return KindInvalid
	}
}

// AttachmentKindValid 校验通用附件扩展名、声明 MIME 与内容签名是否一致。
func AttachmentKindValid(fileName, contentType string, content []byte) bool {
	declared, _, err := mime.ParseMediaType(contentType)
	return err == nil && attachmentKindValid(strings.ToLower(filepath.Ext(fileName)), declared, content)
}

func attachmentKindValid(ext, declared string, content []byte) bool {
	if len(content) == 0 {
		return false
	}
	detected := http.DetectContentType(content)
	switch ext {
	case ".jpg", ".jpeg":
		return declared == "image/jpeg" && detected == declared
	case ".png":
		return declared == "image/png" && detected == declared
	case ".gif":
		return declared == "image/gif" && detected == declared
	case ".webp":
		return declared == "image/webp" && detected == declared
	case ".pdf":
		return declared == "application/pdf" && detected == declared
	case ".txt":
		return declared == "text/plain" && looksLikeText(content)
	case ".md", ".markdown":
		return declared == "text/markdown" && looksLikeText(content)
	case ".json":
		return declared == "application/json" && looksLikeText(content)
	case ".csv":
		return allowedCSVContentType(declared) && looksLikeText(content)
	default:
		return false
	}
}

// BrandImageKindValid 校验品牌图片(校徽、课程封面)的扩展名、声明 MIME 与内容魔数。
// 品牌位只放行 JPEG/PNG/WEBP，不使用通用附件的宽类型集合。
func BrandImageKindValid(fileName, contentType string, content []byte) bool {
	ext := strings.ToLower(filepath.Ext(fileName))
	declared, _, err := mime.ParseMediaType(contentType)
	if err != nil || len(content) == 0 {
		return false
	}
	switch ext {
	case ".jpg", ".jpeg":
		return declared == "image/jpeg" && BrandImageContentType(content) == declared
	case ".png":
		return declared == "image/png" && BrandImageContentType(content) == declared
	case ".webp":
		return declared == "image/webp" && BrandImageContentType(content) == declared
	default:
		return false
	}
}

// BrandImageContentType 按内容魔数判定品牌图片的 MIME，不支持时返回空串。
// 返回值进入响应头或 data URI，不能沿用客户端声明。
func BrandImageContentType(content []byte) string {
	detected := http.DetectContentType(content)
	switch detected {
	case "image/jpeg", "image/png", "image/webp":
		return detected
	default:
		return ""
	}
}

// CourseMaterialKindValid 在普通附件之外仅允许类型与扩展名匹配的课时视频。
func CourseMaterialKindValid(fileName, contentType string, content []byte) bool {
	declared, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	ext := strings.ToLower(filepath.Ext(fileName))
	switch ext {
	case ".mp4":
		return declared == "video/mp4" && http.DetectContentType(content) == declared
	case ".webm":
		return declared == "video/webm" && http.DetectContentType(content) == declared
	default:
		return attachmentKindValid(ext, declared, content)
	}
}

func allowedCSVContentType(declared string) bool {
	switch declared {
	case "text/csv", "application/csv", "application/vnd.ms-excel":
		return true
	default:
		return false
	}
}

func looksLikeText(content []byte) bool {
	for _, b := range content {
		if b == 0 {
			return false
		}
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' {
			return false
		}
	}
	return true
}

// SafeArchiveEntryName 标准化归档条目路径,拒绝目录穿越、绝对路径、Windows 盘符和同名覆盖。
func SafeArchiveEntryName(name string, existing map[string]struct{}) (string, bool) {
	clean, ok := archivePath(name)
	if !ok || clean == "." {
		return "", false
	}
	if _, exists := existing[clean]; exists {
		return "", false
	}
	return clean, true
}

// SafeArchiveDirectoryName 允许 tar -C dir . 产生的根目录占位。
func SafeArchiveDirectoryName(name string) bool {
	_, ok := archivePath(name)
	return ok
}

func archivePath(name string) (string, bool) {
	raw := strings.ReplaceAll(name, "\\", "/")
	if raw == "" || strings.ContainsAny(raw, ":\x00") {
		return "", false
	}
	for segment := range strings.SplitSeq(raw, "/") {
		if segment == ".." {
			return "", false
		}
	}
	clean := path.Clean(raw)
	return clean, fs.ValidPath(clean)
}
