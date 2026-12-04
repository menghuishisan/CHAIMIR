// storage 提供统一对象引用解析,确保模块间传递的 s3:// 引用语义一致。
package storage

import (
	"strings"

	"github.com/minio/minio-go/v7/pkg/s3utils"
)

// ObjectRef 表示一条 s3://bucket/key 形式的对象引用。
type ObjectRef struct {
	Bucket string
	Key    string
}

// ObjectRefString 构造 s3://bucket/key 引用,与解析校验共用同一安全规则。
func ObjectRefString(bucket, key string) (string, error) {
	if !safeObjectRefBucket(bucket) || !safeObjectRefKey(key) {
		return "", ErrObjectRefInvalid
	}
	return "s3://" + bucket + "/" + key, nil
}

// ParseObjectRef 解析 s3://bucket/key 引用,并拒绝会混淆 bucket/key 边界的非法片段。
func ParseObjectRef(raw string) (ObjectRef, error) {
	if !strings.HasPrefix(raw, "s3://") {
		return ObjectRef{}, ErrObjectRefInvalid
	}
	trimmed := strings.TrimPrefix(raw, "s3://")
	idx := strings.Index(trimmed, "/")
	if idx <= 0 || idx == len(trimmed)-1 {
		return ObjectRef{}, ErrObjectRefInvalid
	}
	bucket, key := trimmed[:idx], trimmed[idx+1:]
	if !safeObjectRefBucket(bucket) || !safeObjectRefKey(key) {
		return ObjectRef{}, ErrObjectRefInvalid
	}
	return ObjectRef{Bucket: bucket, Key: key}, nil
}

func safeObjectRefBucket(bucket string) bool {
	return s3utils.CheckValidBucketNameStrict(bucket) == nil
}

// safeObjectRefKey 校验 key 的每一段,禁止空段、首尾空白、当前目录和上级目录。
func safeObjectRefKey(key string) bool {
	for seg := range strings.SplitSeq(key, "/") {
		if seg != strings.TrimSpace(seg) || seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "\\") {
			return false
		}
	}
	return true
}
