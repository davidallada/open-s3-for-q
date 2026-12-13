package compat

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// multipart drives one multipart upload; each test sends parts in its own way.
type multipart struct {
	t     *testing.T
	key   string
	id    *string
	etags map[int32]*string
	done  bool
}

func newMultipart(t *testing.T, key string) *multipart {
	t.Helper()
	out, err := client.CreateMultipartUpload(t.Context(), &s3.CreateMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		t.Fatal(err)
	}
	m := &multipart{t: t, key: key, id: out.UploadId, etags: map[int32]*string{}}
	// A failed test would leave its staged parts on a remote server, where no listing shows them.
	t.Cleanup(func() {
		if m.done {
			return
		}
		_, err := client.AbortMultipartUpload(context.Background(), &s3.AbortMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key), UploadId: m.id})
		if err != nil {
			t.Errorf("AbortMultipartUpload %s: %v", key, err)
		}
	})
	return m
}

func (m *multipart) upload(n int32, body []byte) {
	m.t.Helper()
	out, err := client.UploadPart(m.t.Context(), &s3.UploadPartInput{
		Bucket: aws.String(bucket), Key: aws.String(m.key), UploadId: m.id, PartNumber: aws.Int32(n), Body: bytes.NewReader(body),
	})
	if err != nil {
		m.t.Fatalf("UploadPart %d: %v", n, err)
	}
	m.etags[n] = out.ETag
}

// copyRange fills part n with bytes [from, to) of another object.
func (m *multipart) copyRange(n int32, source string, from, to int) {
	m.t.Helper()
	out, err := client.UploadPartCopy(m.t.Context(), &s3.UploadPartCopyInput{
		Bucket: aws.String(bucket), Key: aws.String(m.key), UploadId: m.id, PartNumber: aws.Int32(n),
		CopySource: aws.String(bucket + "/" + source), CopySourceRange: aws.String(fmt.Sprintf("bytes=%d-%d", from, to-1)),
	})
	if err != nil {
		m.t.Fatalf("UploadPartCopy %d: %v", n, err)
	}
	m.etags[n] = out.CopyPartResult.ETag
}

func (m *multipart) complete() {
	m.t.Helper()
	var parts []types.CompletedPart
	for n := int32(1); n <= int32(len(m.etags)); n++ {
		parts = append(parts, types.CompletedPart{PartNumber: aws.Int32(n), ETag: m.etags[n]})
	}
	_, err := client.CompleteMultipartUpload(m.t.Context(), &s3.CompleteMultipartUploadInput{
		Bucket: aws.String(bucket), Key: aws.String(m.key), UploadId: m.id,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	if err != nil {
		m.t.Fatalf("CompleteMultipartUpload: %v", err)
	}
	m.done = true
}

// split cuts data into consecutive pieces of the given sizes; the remainder is the last piece.
func split(data []byte, sizes ...int) [][]byte {
	var out [][]byte
	for _, s := range sizes {
		out = append(out, data[:s])
		data = data[s:]
	}
	return append(out, data)
}

// R2: parts of different sizes, sent out of order, one of them sent twice.
func TestMultipartNonUniformPartsAnyOrder(t *testing.T) {
	want := randomBytes(t, 17*mib+1000)
	parts := split(want, 5*mib+12345, 6*mib, 5*mib+1)

	m := newMultipart(t, "mp-nonuniform")
	m.upload(2, randomBytes(t, 7*mib)) // wrong bytes and a different size; replaced below
	for _, n := range []int32{3, 1, 4, 2} {
		m.upload(n, parts[n-1])
	}
	m.complete()
	assertObject(t, "mp-nonuniform", want)
}

// R2: a client that copies a large object in 32 MiB ranges with UploadPartCopy.
func TestUploadPartCopyIn32MiBRanges(t *testing.T) {
	source := randomBytes(t, 69*mib+12345)
	putSource(t, "copy-source-32mib", source)

	m := newMultipart(t, "copy-32mib")
	for n, from := int32(1), 0; from < len(source); n, from = n+1, from+32*mib {
		m.copyRange(n, "copy-source-32mib", from, min(from+32*mib, len(source)))
	}
	m.copyRange(2, "copy-source-32mib", 32*mib, 64*mib) // a retried part
	m.complete()
	assertObject(t, "copy-32mib", source)
}

// R2: ranged copies of different sizes mixed with ordinary parts, one part
// sent twice; each part must land at its own offset.
func TestUploadPartCopyNonUniformRanges(t *testing.T) {
	source := randomBytes(t, 30*mib+777)
	putSource(t, "copy-source-mixed", source)
	sizes := []int{6 * mib, 5*mib + 12345, 8 * mib, 5*mib + 1}

	m := newMultipart(t, "copy-mixed")
	from := 0
	for i, piece := range split(source, sizes...) {
		n, to := int32(i+1), from+len(piece)
		if n == 3 {
			m.upload(n, piece) // an ordinary part among copies
		} else {
			m.copyRange(n, "copy-source-mixed", from, to)
		}
		from = to
	}
	m.copyRange(2, "copy-source-mixed", 6*mib, 11*mib+12345) // re-uploaded part
	m.complete()
	assertObject(t, "copy-mixed", source)
}

func putSource(t *testing.T, key string, body []byte) {
	t.Helper()
	_, err := client.PutObject(t.Context(), &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(body)})
	if err != nil {
		t.Fatal(err)
	}
}

// A test that stops before it completes its upload leaves no staged parts behind.
func TestUnfinishedMultipartIsAbortedAtCleanup(t *testing.T) {
	t.Run("stops early", func(t *testing.T) {
		newMultipart(t, "mp-unfinished").upload(1, randomBytes(t, 1000))
		t.Skip("stops before complete")
	})
	out, err := client.ListMultipartUploads(t.Context(), &s3.ListMultipartUploadsInput{Bucket: aws.String(bucket), Prefix: aws.String("mp-unfinished")})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Uploads) != 0 {
		t.Errorf("open uploads under mp-unfinished: %d, want 0", len(out.Uploads))
	}
}
