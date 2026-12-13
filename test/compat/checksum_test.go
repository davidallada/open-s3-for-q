package compat

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

func wantAPIError(t *testing.T, err error, codes ...string) {
	t.Helper()
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("got %v, want an API error with code in %v", err, codes)
	}
	if !slices.Contains(codes, apiErr.ErrorCode()) {
		t.Fatalf("got error code %s, want one of %v", apiErr.ErrorCode(), codes)
	}
}

func wantNoObject(t *testing.T, key string) {
	t.Helper()
	_, err := client.HeadObject(t.Context(), &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	var notFound *types.NotFound
	if !errors.As(err, &notFound) {
		t.Fatalf("HeadObject %s: %v, want NotFound, as a refused write stores nothing", key, err)
	}
}

// R3: each checksum algorithm is stored and returned, and a wrong value is refused.
func TestChecksumAlgorithms(t *testing.T) {
	zeros := func(n int) *string { return aws.String(base64.StdEncoding.EncodeToString(make([]byte, n))) }
	tests := []struct {
		alg      types.ChecksumAlgorithm
		stored   func(*s3.HeadObjectOutput) *string
		setWrong func(*s3.PutObjectInput)
	}{
		{types.ChecksumAlgorithmCrc32, func(o *s3.HeadObjectOutput) *string { return o.ChecksumCRC32 }, func(i *s3.PutObjectInput) { i.ChecksumCRC32 = zeros(4) }},
		{types.ChecksumAlgorithmCrc32c, func(o *s3.HeadObjectOutput) *string { return o.ChecksumCRC32C }, func(i *s3.PutObjectInput) { i.ChecksumCRC32C = zeros(4) }},
		{types.ChecksumAlgorithmCrc64nvme, func(o *s3.HeadObjectOutput) *string { return o.ChecksumCRC64NVME }, func(i *s3.PutObjectInput) { i.ChecksumCRC64NVME = zeros(8) }},
		{types.ChecksumAlgorithmSha1, func(o *s3.HeadObjectOutput) *string { return o.ChecksumSHA1 }, func(i *s3.PutObjectInput) { i.ChecksumSHA1 = zeros(20) }},
		{types.ChecksumAlgorithmSha256, func(o *s3.HeadObjectOutput) *string { return o.ChecksumSHA256 }, func(i *s3.PutObjectInput) { i.ChecksumSHA256 = zeros(32) }},
	}
	body := randomBytes(t, 1*mib+3)
	for _, tc := range tests {
		t.Run(string(tc.alg), func(t *testing.T) {
			ctx := t.Context()
			key := "checksum-" + string(tc.alg)
			_, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(body), ChecksumAlgorithm: tc.alg})
			if err != nil {
				t.Fatal(err)
			}
			head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), ChecksumMode: types.ChecksumModeEnabled})
			if err != nil {
				t.Fatal(err)
			}
			if aws.ToString(tc.stored(head)) == "" {
				t.Errorf("HeadObject returned no %s checksum", tc.alg)
			}
			assertObject(t, key, body)

			bad := &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key + "-wrong"), Body: bytes.NewReader(body)}
			tc.setWrong(bad)
			_, err = client.PutObject(ctx, bad)
			wantAPIError(t, err, "BadDigest")
			wantNoObject(t, key+"-wrong")
		})
	}
}

// R3: Content-MD5 is verified.
func TestContentMD5(t *testing.T) {
	ctx := t.Context()
	body := randomBytes(t, 1*mib)
	sum := md5.Sum(body)
	_, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("md5-ok"), Body: bytes.NewReader(body),
		ContentMD5: aws.String(base64.StdEncoding.EncodeToString(sum[:]))})
	if err != nil {
		t.Fatal(err)
	}
	assertObject(t, "md5-ok", body)

	_, err = client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("md5-wrong"), Body: bytes.NewReader(body),
		ContentMD5: aws.String(base64.StdEncoding.EncodeToString(make([]byte, 16)))})
	wantAPIError(t, err, "BadDigest", "InvalidDigest")
	wantNoObject(t, "md5-wrong")
}

// R3: an SDK with default settings. For a body it cannot rewind, the SDK
// streams it as aws-chunked with the checksum in a trailer.
func TestDefaultSettingsStreamedTrailer(t *testing.T) {
	if strings.HasPrefix(endpoint, "http://") {
		t.Skip("the SDK refuses to stream a body it cannot seek over plain HTTP")
	}
	body := randomBytes(t, 3*mib+5)
	_, err := client.PutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String("default-stream"),
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: aws.Int64(int64(len(body))),
	})
	if err != nil {
		t.Fatal(err)
	}
	sent := *lastRequest.Load()
	if got := sent.Get("X-Amz-Trailer"); got != "x-amz-checksum-crc32" {
		t.Errorf("request trailer header = %q, want x-amz-checksum-crc32; the test did not exercise the trailer path", got)
	}
	if got := sent.Get("Content-Encoding"); got != "aws-chunked" {
		t.Errorf("request content encoding = %q, want aws-chunked", got)
	}
	assertObject(t, "default-stream", body)
}

// R3: an SDK with default settings, for a body it can rewind and for a multipart upload.
func TestDefaultSettings(t *testing.T) {
	ctx := t.Context()
	small := randomBytes(t, 2*mib+1)
	out, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("default-small"), Body: bytes.NewReader(small)})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(out.ChecksumCRC32) == "" {
		t.Error("PutObject returned no CRC32, the SDK's default checksum")
	}
	assertObject(t, "default-small", small)

	big := randomBytes(t, 20*mib+13) // above the transfer manager's 16 MiB multipart threshold
	_, err = transfermanager.New(client).UploadObject(ctx, &transfermanager.UploadObjectInput{
		Bucket: aws.String(bucket), Key: aws.String("default-multipart"), Body: bytes.NewReader(big),
	})
	if err != nil {
		t.Fatal(err)
	}
	assertObject(t, "default-multipart", big)
}

// An object's ETag is its checksum, not an MD5 the server would have to compute as well: for a
// client that sends no checksum, the CRC64NVME the server computes itself.
func TestETagIsTheChecksum(t *testing.T) {
	out, err := client.PutObject(t.Context(), &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("etag"), Body: strings.NewReader("hello")},
		func(o *s3.Options) { o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired })
	if err != nil {
		t.Fatal(err)
	}
	if want := `"CRC64NVME-` + aws.ToString(out.ChecksumCRC64NVME) + `"`; aws.ToString(out.ETag) != want {
		t.Fatalf("ETag = %s, want %s", aws.ToString(out.ETag), want)
	}
}
