package compat

import (
	"bytes"
	"io"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// TestThroughput measures one stream of each data operation and logs MiB/s. It asserts nothing
// about speed. It runs only with OS3Q_COMPAT_THROUGHPUT_MIB set to the object size, and with -v:
//
//	OS3Q_COMPAT_THROUGHPUT_MIB=1024 go test -v -run '^TestThroughput$' ./test/compat
//
// Against the NAS (OS3Q_COMPAT_ENDPOINT) it is the before and after of a performance change.
func TestThroughput(t *testing.T) {
	mibs, err := strconv.Atoi(os.Getenv("OS3Q_COMPAT_THROUGHPUT_MIB"))
	if err != nil {
		t.Skip("OS3Q_COMPAT_THROUGHPUT_MIB is not set to a size")
	}
	const part = 32 * mib // a typical 32 MiB multipart copy and upload part size
	if mibs < 32 || mibs%32 != 0 {
		t.Fatalf("OS3Q_COMPAT_THROUGHPUT_MIB=%d: want a multiple of 32", mibs)
	}
	// Random, so the NAS's compression has nothing to save.
	data := randomBytes(t, mibs*mib)
	timed := func(name string, f func()) {
		start := time.Now()
		f()
		d := time.Since(start).Seconds()
		t.Logf("%-28s %6.2f s %6.0f MiB/s", name, d, float64(mibs)/d)
	}
	put := func(key string, optFns ...func(*s3.Options)) {
		_, err := client.PutObject(t.Context(), &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(data)}, optFns...)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Older SDKs (such as aws-sdk-go v1) send no checksum: the server computes the ETag and its own checksum.
	timed("PutObject, no checksum", func() {
		put("throughput/plain", func(o *s3.Options) { o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired })
	})
	timed("PutObject, SDK default", func() { put("throughput/default") })
	timed("GetObject", func() {
		out, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String("throughput/plain")})
		if err != nil {
			t.Fatal(err)
		}
		defer out.Body.Close()
		if _, err := io.Copy(io.Discard, out.Body); err != nil {
			t.Fatal(err)
		}
	})
	timed("CopyObject", func() {
		_, err := client.CopyObject(t.Context(), &s3.CopyObjectInput{Bucket: aws.String(bucket), Key: aws.String("throughput/copy"), CopySource: aws.String(bucket + "/throughput/plain")})
		if err != nil {
			t.Fatal(err)
		}
	})
	uploaded := newMultipart(t, "throughput/multipart")
	timed("UploadPart, 32 MiB parts", func() {
		for n := range mibs / 32 {
			uploaded.upload(int32(n+1), data[n*part:(n+1)*part])
		}
	})
	timed("CompleteMultipartUpload", uploaded.complete)
	copied := newMultipart(t, "throughput/multipart-copy")
	timed("UploadPartCopy, 32 MiB parts", func() {
		for n := range mibs / 32 {
			copied.copyRange(int32(n+1), "throughput/plain", n*part, (n+1)*part)
		}
	})
	timed("Complete of copied parts", copied.complete)
}
