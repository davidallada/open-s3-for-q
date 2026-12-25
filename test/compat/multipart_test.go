package compat

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"hash/crc64"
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
	parts map[int32]types.CompletedPart
	done  bool
}

func newMultipart(t *testing.T, key string) *multipart {
	t.Helper()
	return newChecksumMultipart(t, key, "", "")
}

// newChecksumMultipart starts an upload whose parts and object get this kind of checksum; empty
// values leave the headers out.
func newChecksumMultipart(t *testing.T, key string, alg types.ChecksumAlgorithm, kind types.ChecksumType) *multipart {
	t.Helper()
	out, err := client.CreateMultipartUpload(t.Context(), &s3.CreateMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key), ChecksumAlgorithm: alg, ChecksumType: kind})
	if err != nil {
		t.Fatal(err)
	}
	m := &multipart{t: t, key: key, id: out.UploadId, parts: map[int32]types.CompletedPart{}}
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
	m.parts[n] = types.CompletedPart{PartNumber: aws.Int32(n), ETag: out.ETag}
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
	r := out.CopyPartResult
	m.parts[n] = types.CompletedPart{PartNumber: aws.Int32(n), ETag: r.ETag, ChecksumCRC32: r.ChecksumCRC32, ChecksumCRC64NVME: r.ChecksumCRC64NVME, ChecksumSHA256: r.ChecksumSHA256}
}

func (m *multipart) complete() {
	m.t.Helper()
	var parts []types.CompletedPart
	for n := int32(1); n <= int32(len(m.parts)); n++ {
		parts = append(parts, m.parts[n])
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

// R2, R3: a part copied from a range has the checksum of that range, not the one stored with its
// source (versitygw issue 2729), so the finished object's checksum and ETag are those of its bytes.
func TestUploadPartCopyRangeChecksums(t *testing.T) {
	const crc32Alg, crc64Alg, sha256Alg = types.ChecksumAlgorithmCrc32, types.ChecksumAlgorithmCrc64nvme, types.ChecksumAlgorithmSha256
	digest := func(alg types.ChecksumAlgorithm, b []byte) []byte {
		switch alg {
		case crc32Alg:
			return binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE(b))
		case crc64Alg:
			return binary.BigEndian.AppendUint64(nil, crc64.Checksum(b, crc64.MakeTable(0x9a6c9329ac4bc9b5)))
		}
		sum := sha256.Sum256(b)
		return sum[:]
	}
	b64 := base64.StdEncoding.EncodeToString

	const half = 5 * mib // the smallest a part before the last may be
	data := randomBytes(t, half+12345)
	halves := [][]byte{data[:half], data[half:]}
	for _, alg := range []types.ChecksumAlgorithm{crc32Alg, crc64Alg, sha256Alg} {
		_, err := client.PutObject(t.Context(), &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("copy-source-" + string(alg)), Body: bytes.NewReader(data), ChecksumAlgorithm: alg})
		if err != nil {
			t.Fatal(err)
		}
	}
	// A source that was a multipart upload itself: its checksum is one of its parts' checksums. Its
	// parts come from an object with another algorithm, so issue 2729 does not reach them.
	m := newChecksumMultipart(t, "copy-source-CRC32-parts", crc32Alg, types.ChecksumTypeComposite)
	m.copyRange(1, "copy-source-CRC64NVME", 0, half)
	m.copyRange(2, "copy-source-CRC64NVME", half, len(data))
	m.complete()

	for _, tc := range []struct {
		source string
		upload types.ChecksumAlgorithm
		kind   types.ChecksumType
	}{
		{"CRC64NVME", crc64Alg, types.ChecksumTypeFullObject},
		{"CRC32", crc32Alg, types.ChecksumTypeFullObject},
		{"CRC32", crc64Alg, types.ChecksumTypeFullObject},
		{"SHA256", sha256Alg, types.ChecksumTypeComposite},
		{"CRC32-parts", crc32Alg, types.ChecksumTypeComposite},
		// As a container registry copies: an upload that names no algorithm gets a CRC64NVME.
		{"CRC64NVME", "", ""},
		{"CRC32", "", ""},
	} {
		t.Run(fmt.Sprintf("%s to %s", tc.source, cmp.Or(tc.upload, "none")), func(t *testing.T) {
			key := fmt.Sprintf("copy-checksum-%s-%s", tc.source, tc.upload)
			m := newChecksumMultipart(t, key, tc.upload, tc.kind)
			m.copyRange(1, "copy-source-"+tc.source, 0, half)
			m.copyRange(2, "copy-source-"+tc.source, half, len(data))
			var digests []byte
			for i, body := range halves {
				want := ""
				if tc.upload != "" {
					digests = append(digests, digest(tc.upload, body)...)
					want = b64(digest(tc.upload, body))
				}
				p := m.parts[int32(i+1)]
				if got := aws.ToString(cmp.Or(p.ChecksumCRC32, p.ChecksumCRC64NVME, p.ChecksumSHA256)); got != want {
					t.Errorf("part %d: checksum %q, want %q", i+1, got, want)
				}
			}
			m.complete()

			alg := cmp.Or(tc.upload, crc64Alg)
			want := b64(digest(alg, data))
			if tc.kind == types.ChecksumTypeComposite {
				want = b64(digest(alg, digests)) + "-2"
			}
			head, err := client.HeadObject(t.Context(), &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), ChecksumMode: types.ChecksumModeEnabled})
			if err != nil {
				t.Fatal(err)
			}
			if got := aws.ToString(cmp.Or(head.ChecksumCRC32, head.ChecksumCRC64NVME, head.ChecksumSHA256)); got != want {
				t.Errorf("object checksum %q, want %q", got, want)
			}
			if got, want := aws.ToString(head.ETag), fmt.Sprintf(`"%s-%s"`, alg, want); got != want {
				t.Errorf("ETag %s, want %s", got, want)
			}
			assertObject(t, key, data)
		})
	}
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
