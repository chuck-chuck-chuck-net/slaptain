/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

// memParts collects the parts a Cut writes, in order.
type memParts struct {
	names []string
	data  map[string]*bytes.Buffer
}

type nopCloser struct{ *bytes.Buffer }

func (nopCloser) Close() error { return nil }

func (m *memParts) create(name string) (io.WriteCloser, error) {
	if m.data == nil {
		m.data = map[string]*bytes.Buffer{}
	}
	b := &bytes.Buffer{}
	m.names = append(m.names, name)
	m.data[name] = b
	return nopCloser{b}, nil
}

// testLDIF builds n slapcat-like entries; random=true makes the values
// incompressible, the worst case for a compressed-size bound.
func testLDIF(t *testing.T, n int, random bool) []byte {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("dn: dc=example,dc=org\nobjectClass: dcObject\nobjectClass: organization\n" +
		"dc: example\no: example\ncontextCSN: 20261215100000.000000Z#000000#001#000000\n" +
		"contextCSN: 20261215100001.000000Z#000000#002#000000\n\n")
	for i := range n {
		val := strings.Repeat(fmt.Sprintf("value-%d ", i%7), 12)
		if random {
			raw := make([]byte, 60)
			if _, err := rand.Read(raw); err != nil {
				t.Fatal(err)
			}
			val = hex.EncodeToString(raw)
		}
		fmt.Fprintf(&b, "dn: uid=user%d,dc=example,dc=org\nobjectClass: inetOrgPerson\nuid: user%d\ncn: %s\nsn: x\n\n", i, i, val)
	}
	return b.Bytes()
}

func TestCut(t *testing.T) {
	cases := []struct {
		name     string
		entries  int
		random   bool
		partSize int64
		minParts int
	}{
		{"compressible, many parts", 4000, false, 4 << 10, 2},
		{"incompressible, many parts", 2000, true, 8 << 10, 10},
		{"minimum part size", 300, true, MinPartSize, 10},
		{"fits in one part", 50, false, DefaultPartSize, 1},
		{"empty input", -1, false, 4 << 10, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ldif []byte
			if tc.entries >= 0 {
				ldif = testLDIF(t, tc.entries, tc.random)
			}
			var sink memParts
			res, err := Cut(bytes.NewReader(ldif), tc.partSize, sink.create)
			if err != nil {
				t.Fatalf("Cut: %v", err)
			}
			if len(res.Parts) < tc.minParts {
				t.Fatalf("got %d parts, want at least %d", len(res.Parts), tc.minParts)
			}
			if len(res.Parts) != len(sink.names) {
				t.Fatalf("result names %d parts, sink got %d", len(res.Parts), len(sink.names))
			}
			var concat bytes.Buffer
			for i, p := range res.Parts {
				if p.Name != PartName(i+1) || sink.names[i] != p.Name {
					t.Fatalf("part %d named %q (sink %q), want %q", i, p.Name, sink.names[i], PartName(i+1))
				}
				data := sink.data[p.Name].Bytes()
				if int64(len(data)) > tc.partSize {
					t.Errorf("part %s is %d bytes, over partSize %d", p.Name, len(data), tc.partSize)
				}
				if p.Size != int64(len(data)) {
					t.Errorf("part %s: recorded size %d, actual %d", p.Name, p.Size, len(data))
				}
				sum := sha256.Sum256(data)
				if p.SHA256 != hex.EncodeToString(sum[:]) {
					t.Errorf("part %s: recorded sha256 %s, actual %x", p.Name, p.SHA256, sum)
				}
				// Each part is a complete gzip stream on its own.
				zr, err := gzip.NewReader(bytes.NewReader(data))
				if err != nil {
					t.Fatalf("part %s is not gzip: %v", p.Name, err)
				}
				zr.Multistream(false)
				if _, err := io.Copy(io.Discard, zr); err != nil {
					t.Fatalf("part %s does not decompress on its own: %v", p.Name, err)
				}
				concat.Write(data)
			}
			// cat part-* | gunzip gives back the LDIF.
			zr, err := gzip.NewReader(&concat)
			if err != nil {
				t.Fatalf("concatenation is not gzip: %v", err)
			}
			got, err := io.ReadAll(zr)
			if err != nil {
				t.Fatalf("concatenation does not decompress: %v", err)
			}
			if !bytes.Equal(got, ldif) {
				t.Fatalf("concatenated parts decompress to %d bytes, want the original %d", len(got), len(ldif))
			}
			if res.LDIFBytes != int64(len(ldif)) {
				t.Errorf("LDIFBytes %d, want %d", res.LDIFBytes, len(ldif))
			}
			wantEntries := int64(0)
			if tc.entries >= 0 {
				wantEntries = int64(tc.entries + 1)
			}
			if res.EntryCount != wantEntries {
				t.Errorf("EntryCount %d, want %d", res.EntryCount, wantEntries)
			}
			if tc.entries >= 0 {
				want := []string{"20261215100000.000000Z#000000#001#000000", "20261215100001.000000Z#000000#002#000000"}
				if !reflect.DeepEqual(res.ContextCSN, want) {
					t.Errorf("ContextCSN %v, want %v", res.ContextCSN, want)
				}
			}
		})
	}
}

// Compressed size is what is bounded, not the LDIF: compressible data must
// fill its parts, or a 1 GiB partSize would cut a 1 GB dump into five.
func TestCutFillsPartsByCompressedSize(t *testing.T) {
	ldif := testLDIF(t, 20000, false)
	const partSize = 16 << 10
	var sink memParts
	res, err := Cut(bytes.NewReader(ldif), partSize, sink.create)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Parts) < 3 {
		t.Fatalf("got %d parts, the fixture needs at least 3 to judge fill", len(res.Parts))
	}
	for _, p := range res.Parts[:len(res.Parts)-1] {
		if p.Size < partSize/2 {
			t.Errorf("part %s is %d bytes: a part other than the last should be filled to at least half of %d",
				p.Name, p.Size, partSize)
		}
	}
}

func TestCutRejectsTinyPartSize(t *testing.T) {
	var sink memParts
	if _, err := Cut(strings.NewReader("dn: dc=x\n\n"), MinPartSize-1, sink.create); err == nil {
		t.Fatal("Cut accepted a partSize below MinPartSize")
	}
}

// Lines longer than any internal buffer, and the "dn:" of an entry split
// across reads, still count.
func TestCutCountsEntriesAcrossReadBoundaries(t *testing.T) {
	long := strings.Repeat("y", 300000)
	ldif := "dn: dc=x\ndc: x\n\ndn: cn=a,dc=x\ndescription: " + long + "\n\ndn: cn=b,dc=x\ncn: b\n\n"
	var sink memParts
	res, err := Cut(iotestOneByte(strings.NewReader(ldif)), 64<<10, sink.create)
	if err != nil {
		t.Fatal(err)
	}
	if res.EntryCount != 3 {
		t.Fatalf("EntryCount %d, want 3", res.EntryCount)
	}
}

// The suffix entry's contextCSN is what slapd last persisted, at a syncprov
// checkpoint or a clean shutdown, so it can trail the entries the dump holds.
// Measured on a seeded cluster: contextCSN …47.904473Z while the dump held
// entries up to …48.566141Z. The recorded vector is, per serverID, the newer of
// the persisted contextCSN and the newest entryCSN in the dump: a serverID whose
// entries were all deleted since keeps its contextCSN value, and one the
// persisted vector has not caught up with yet comes from its entries.
func TestCutContextCSNIsTheDumpsPosition(t *testing.T) {
	ldif := "dn: dc=example,dc=org\ndc: example\n" +
		"entryCSN: 20261215102747.881319Z#000000#001#000000\n" +
		"contextCSN: 20261215102747.904473Z#000000#001#000000\n" +
		"contextCSN: 20261215090000.000000Z#000000#002#000000\n\n" +
		"dn: uid=a,dc=example,dc=org\nuid: a\n" +
		"entryCSN: 20261215102748.566141Z#000000#001#000000\n\n" +
		"dn: uid=b,dc=example,dc=org\nuid: b\n" +
		"entryCSN: 20261215102748.100000Z#000000#001#000000\n\n" +
		"dn: uid=c,dc=example,dc=org\nuid: c\n" +
		"entryCSN: 20261215080000.000000Z#000000#002#000000\n\n" +
		"dn: uid=d,dc=example,dc=org\nuid: d\n" +
		"entryCSN: 20261215110000.000000Z#000000#003#000000\n\n"
	want := []string{
		"20261215102748.566141Z#000000#001#000000", // an entry is newer than the persisted value
		"20261215090000.000000Z#000000#002#000000", // the persisted value is newer: kept
		"20261215110000.000000Z#000000#003#000000", // only in entries
	}
	for name, r := range map[string]io.Reader{
		"whole":        strings.NewReader(ldif),
		"7-byte reads": iotestOneByte(strings.NewReader(ldif)),
	} {
		t.Run(name, func(t *testing.T) {
			var sink memParts
			res, err := Cut(r, 64<<10, sink.create)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(res.ContextCSN, want) {
				t.Fatalf("ContextCSN\n got %v\nwant %v", res.ContextCSN, want)
			}
		})
	}
}

// Without syncprov the suffix entry has no contextCSN and the database is in no
// replication timeline: the vector stays empty even though entries carry
// entryCSN.
func TestCutContextCSNEmptyWithoutSyncprov(t *testing.T) {
	ldif := "dn: dc=x\ndc: x\nentryCSN: 20261215102747.881319Z#000000#001#000000\n\n" +
		"dn: cn=a,dc=x\ncn: a\nentryCSN: 20261215102748.000000Z#000000#001#000000\n\n"
	var sink memParts
	res, err := Cut(strings.NewReader(ldif), 64<<10, sink.create)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ContextCSN) != 0 {
		t.Fatalf("ContextCSN %v, want empty", res.ContextCSN)
	}
}

// A delete leaves no entryCSN in a dump, and slapd persists contextCSN only at
// a checkpoint, so after a trailing delete neither the suffix entry nor any
// entry shows the position the source had reached. The floor is the source's
// live contextCSN, read before the dump: per serverID the newest of floor,
// persisted value and entries wins. As seen in CI on 2026-12-16: marker added
// at …41:21.031, deleted at …43:15.129, dumped at …45:41 without a checkpoint.
func TestCutFloorCoversATrailingDelete(t *testing.T) {
	ldif := "dn: dc=example,dc=org\ndc: example\n" +
		"entryCSN: 20261216074000.000000Z#000000#001#000000\n" +
		"contextCSN: 20261216074121.031679Z#000000#001#000000\n\n" +
		"dn: uid=a,dc=example,dc=org\nuid: a\n" +
		"entryCSN: 20261216074500.000000Z#000000#002#000000\n\n"
	floor := []string{
		"20261216074315.129215Z#000000#001#000000", // the delete: newer than anything in the dump
		"20261216074400.000000Z#000000#002#000000", // older than an entry written after the read
		"20261216070000.000000Z#000000#003#000000", // a serverID the dump does not show at all
	}
	want := []string{
		"20261216074315.129215Z#000000#001#000000",
		"20261216074500.000000Z#000000#002#000000",
		"20261216070000.000000Z#000000#003#000000",
	}
	var sink memParts
	res, err := CutWithFloor(strings.NewReader(ldif), 64<<10, floor, sink.create)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.ContextCSN, want) {
		t.Fatalf("ContextCSN\n got %v\nwant %v", res.ContextCSN, want)
	}
}

// A suffix entry that has not stored a contextCSN yet (no checkpoint since the
// database was created) is still in a replication timeline when the live read
// says so: the floor and the entries make the position.
func TestCutFloorWithoutPersistedContextCSN(t *testing.T) {
	ldif := "dn: dc=x\ndc: x\nentryCSN: 20261215102747.881319Z#000000#001#000000\n\n" +
		"dn: cn=a,dc=x\ncn: a\nentryCSN: 20261215102748.000000Z#000000#001#000000\n\n"
	floor := []string{"20261215102747.900000Z#000000#001#000000"}
	var sink memParts
	res, err := CutWithFloor(strings.NewReader(ldif), 64<<10, floor, sink.create)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"20261215102748.000000Z#000000#001#000000"}
	if !reflect.DeepEqual(res.ContextCSN, want) {
		t.Fatalf("ContextCSN\n got %v\nwant %v", res.ContextCSN, want)
	}
}

// iotestOneByte returns a reader that reads at most 7 bytes at a time.
func iotestOneByte(r io.Reader) io.Reader { return &smallReader{r} }

type smallReader struct{ r io.Reader }

func (s *smallReader) Read(p []byte) (int, error) {
	if len(p) > 7 {
		p = p[:7]
	}
	return s.r.Read(p)
}

func validManifest() Manifest {
	return Manifest{
		FormatVersion: ManifestFormatVersion,
		Cluster:       "slapd", Database: "db", Suffix: "dc=example,dc=org",
		Timestamp: "2026-12-15T10:00:00Z", SourcePod: "slapd-0",
		Databases: []string{"db"},
		Parts:     []Part{{Name: PartName(1), Size: 10, SHA256: strings.Repeat("a", 64)}},
	}
}

func TestManifestValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Manifest)
		wantErr string
	}{
		{"valid", func(*Manifest) {}, ""},
		{"newer format", func(m *Manifest) { m.FormatVersion = 2 }, "format version 2"},
		{"no format", func(m *Manifest) { m.FormatVersion = 0 }, "format version 0"},
		{"no parts", func(m *Manifest) { m.Parts = nil }, "no parts"},
		{"no suffix", func(m *Manifest) { m.Suffix = "" }, "suffix"},
		{"bad part name", func(m *Manifest) { m.Parts[0].Name = "../x" }, `"../x"`},
		{"part out of order", func(m *Manifest) { m.Parts[0].Name = PartName(2) }, "out of order"},
		{"bad checksum", func(m *Manifest) { m.Parts[0].SHA256 = "zz" }, "sha256"},
		{"negative size", func(m *Manifest) { m.Parts[0].Size = -1 }, "size"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := validManifest()
			tc.mutate(&m)
			err := m.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("valid manifest refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got %v, want an error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestPartName(t *testing.T) {
	if got := PartName(1); got != "part-0001.ldif.gz" {
		t.Fatalf("PartName(1) = %q", got)
	}
	if got := PartName(12345); got != "part-12345.ldif.gz" {
		t.Fatalf("PartName(12345) = %q", got)
	}
}

func TestClassifyKey(t *testing.T) {
	cases := map[string]KeyKind{
		"p/slapd/db/20261215T100000Z/manifest.json":      KeySet,
		"slapd/db/20261215T100000Z/manifest.json":        KeySet,
		"p/slapd/db/20261215T100000Z/part-0001.ldif.gz":  KeyPart,
		"p/slapd/db/20261215T100000Z/part-12345.ldif.gz": KeyPart,
		"p/slapd/db/20261215T100000Z.ldif.gz":            KeySingleObject,
		"legacy/dump.ldif.gz":                            KeySingleObject,
		"glue-e2e/artifact.ldif.gz":                      KeySingleObject,
		"x/not-a-manifest.json":                          KeySingleObject,
	}
	for key, want := range cases {
		if got := ClassifyKey(key); got != want {
			t.Errorf("ClassifyKey(%q) = %v, want %v", key, got, want)
		}
	}
	if got := SetPrefix("p/c/d/T/manifest.json"); got != "p/c/d/T/" {
		t.Errorf("SetPrefix = %q", got)
	}
}

// memStore is an ObjectGetter over a map.
type memStore map[string][]byte

func (m memStore) GetObject(_ context.Context, key string) (io.ReadCloser, error) {
	b, ok := m[key]
	if !ok {
		return nil, fmt.Errorf("get %s: %w", key, ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// storedSet cuts ldif into a set under prefix and returns the store and the
// manifest key.
func storedSet(t *testing.T, ldif []byte, partSize int64) (memStore, string) {
	t.Helper()
	var sink memParts
	res, err := Cut(bytes.NewReader(ldif), partSize, sink.create)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "p/slapd/db/20261215T100000Z/"
	store := memStore{}
	for _, p := range res.Parts {
		store[prefix+p.Name] = sink.data[p.Name].Bytes()
	}
	m := validManifest()
	m.Parts = res.Parts
	m.EntryCount, m.LDIFBytes = res.EntryCount, res.LDIFBytes
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	store[prefix+ManifestName] = raw
	return store, prefix + ManifestName
}

func TestVerifySet(t *testing.T) {
	ldif := testLDIF(t, 3000, false)
	cases := []struct {
		name    string
		damage  func(s memStore, prefix string)
		wantErr string // "" = verifies
	}{
		{"intact set", func(memStore, string) {}, ""},
		{"missing manifest", func(s memStore, p string) { delete(s, p+ManifestName) }, "no manifest"},
		{"missing part", func(s memStore, p string) { delete(s, p+PartName(2)) }, PartName(2)},
		{"truncated part", func(s memStore, p string) { s[p+PartName(2)] = s[p+PartName(2)][:100] }, PartName(2)},
		{"longer part", func(s memStore, p string) { s[p+PartName(3)] = append(append([]byte{}, s[p+PartName(3)]...), 0) }, PartName(3)},
		{"altered part, same size", func(s memStore, p string) {
			b := append([]byte{}, s[p+PartName(2)]...)
			b[len(b)/2] ^= 0xff
			s[p+PartName(2)] = b
		}, PartName(2)},
		{"unparseable manifest", func(s memStore, p string) { s[p+ManifestName] = []byte("{") }, "manifest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, key := storedSet(t, ldif, 4<<10)
			if n := len(store) - 1; n < 3 {
				t.Fatalf("fixture made %d parts, need at least 3", n)
			}
			tc.damage(store, SetPrefix(key))
			var got bytes.Buffer
			m, err := ReadManifest(context.Background(), store, key)
			if err == nil {
				_, err = io.Copy(&got, NewSetReader(context.Background(), store, key, m))
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("intact set refused: %v", err)
				}
				zr, err := gzip.NewReader(&got)
				if err != nil {
					t.Fatal(err)
				}
				out, err := io.ReadAll(zr)
				if err != nil || !bytes.Equal(out, ldif) {
					t.Fatalf("verified stream does not decompress to the LDIF (err %v)", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got %v, want a refusal naming %q", err, tc.wantErr)
			}
			// A refusal about one part names it structurally too, so the
			// preflight Job can report it (decision 3).
			wantPart := ""
			if strings.HasPrefix(tc.wantErr, "part-") {
				wantPart = tc.wantErr
			}
			if got := FailingPart(err); got != wantPart {
				t.Fatalf("FailingPart = %q, want %q", got, wantPart)
			}
		})
	}
}

func TestSetDeletionOrder(t *testing.T) {
	const (
		mk = "p/c/d/T/manifest.json"
		p1 = "p/c/d/T/part-0001.ldif.gz"
		p2 = "p/c/d/T/part-0002.ldif.gz"
	)
	cases := []struct {
		name   string
		listed []string
		want   []string
	}{
		{"manifest first, parts after", []string{p1, mk, p2}, []string{mk, p1, p2}},
		{"manifest already gone", []string{p2, p1}, []string{p1, p2}},
		{"nothing left", nil, nil},
		{"only the manifest", []string{mk}, []string{mk}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SetDeletionOrder(mk, tc.listed); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
