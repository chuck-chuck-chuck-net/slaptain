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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
)

// A backup is a set (ADR-014 amendment 2026-12-14, decision 1):
//
//	<prefix>/<cluster>/<database>/<timestamp>/part-0001.ldif.gz
//	                                         /part-0002.ldif.gz …
//	                                         /manifest.json
//
// Each part is a complete gzip member of at most partSize bytes, so the
// concatenated parts are one valid gzip file of the whole LDIF. The manifest is
// written last and marks the set complete.

const (
	// ManifestName is the set's manifest object, relative to the set prefix.
	ManifestName = "manifest.json"
	// ManifestFormatVersion is the manifest format this code writes and reads.
	ManifestFormatVersion = 1
	// DefaultPartSize is storage.s3.partSize when unset: 1 GiB.
	DefaultPartSize int64 = 1 << 30
	// MinPartSize is the smallest partSize the cutter accepts.
	MinPartSize int64 = 1 << 10
)

// ErrNotFound is what an ObjectStore returns for a key that does not exist.
var ErrNotFound = errors.New("object not found")

// Part is one part of a set, as the manifest records it.
type Part struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest describes a complete backup set.
type Manifest struct {
	FormatVersion    int      `json:"formatVersion"`
	Cluster          string   `json:"cluster"`
	Database         string   `json:"database"`
	Suffix           string   `json:"suffix"`
	Timestamp        string   `json:"timestamp"`
	SourcePod        string   `json:"sourcePod"`
	SourceContextCSN []string `json:"sourceContextCSN,omitempty"`
	Databases        []string `json:"databases"`
	EntryCount       int64    `json:"entryCount"`
	LDIFBytes        int64    `json:"ldifBytes"`
	Parts            []Part   `json:"parts"`
}

// partNameRE matches a part's object name.
var partNameRE = regexp.MustCompile(`^part-[0-9]{4,}\.ldif\.gz$`)

// maxManifestBytes bounds how much of a manifest object is read.
const maxManifestBytes = 16 << 20

// Validate checks that a manifest is one this code can verify a set against.
func (m *Manifest) Validate() error {
	if m.FormatVersion != ManifestFormatVersion {
		return fmt.Errorf("manifest has format version %d; this operator reads version %d",
			m.FormatVersion, ManifestFormatVersion)
	}
	if m.Suffix == "" {
		return errors.New("manifest names no suffix")
	}
	if len(m.Parts) == 0 {
		return errors.New("manifest lists no parts")
	}
	for i, p := range m.Parts {
		switch {
		case !partNameRE.MatchString(p.Name):
			return fmt.Errorf("manifest part %d has an invalid name %q", i+1, p.Name)
		case p.Name != PartName(i+1):
			return fmt.Errorf("manifest part %q is out of order: position %d is %q", p.Name, i+1, PartName(i+1))
		case p.Size <= 0:
			return fmt.Errorf("manifest part %q has size %d", p.Name, p.Size)
		}
		if b, err := hex.DecodeString(p.SHA256); err != nil || len(b) != sha256.Size {
			return fmt.Errorf("manifest part %q has an invalid sha256 %q", p.Name, p.SHA256)
		}
	}
	return nil
}

// KeyKind classifies a restore source key.
type KeyKind int

const (
	// KeySingleObject is a backup from before sets: one gzip object, restored
	// unverified.
	KeySingleObject KeyKind = iota
	// KeySet is a set's manifest key.
	KeySet
	// KeyPart is one part of a set. Restoring it alone would load a fragment,
	// so it is refused.
	KeyPart
)

// ClassifyKey tells a set's manifest from a single-object backup and from a
// part key.
func ClassifyKey(key string) KeyKind {
	switch base := path.Base(key); {
	case base == ManifestName:
		return KeySet
	case partNameRE.MatchString(base):
		return KeyPart
	default:
		return KeySingleObject
	}
}

// SetPrefix is the prefix every object of the set named by manifestKey shares,
// with its trailing slash.
func SetPrefix(manifestKey string) string {
	return strings.TrimSuffix(manifestKey, ManifestName)
}

// ObjectGetter reads an object. A missing key is ErrNotFound.
type ObjectGetter interface {
	GetObject(ctx context.Context, key string) (io.ReadCloser, error)
}

// ReadManifest fetches, parses and validates a set's manifest. A missing
// manifest is refused: the set is incomplete or not a set.
func ReadManifest(ctx context.Context, g ObjectGetter, manifestKey string) (*Manifest, error) {
	body, err := g.GetObject(ctx, manifestKey)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("backup set %s has no manifest (%s): the backup is incomplete or this is not a backup set",
			SetPrefix(manifestKey), ManifestName)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(body, maxManifestBytes))
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", manifestKey, err)
	}
	m := &Manifest{}
	if err := json.Unmarshal(raw, m); err != nil {
		return nil, fmt.Errorf("manifest %s does not parse: %w", manifestKey, err)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("manifest %s: %w", manifestKey, err)
	}
	return m, nil
}

// NewSetReader returns the concatenation of the set's parts, in manifest
// order, verifying each part's size and sha256 as it is read. A missing,
// short, long or altered part fails the read with an error naming the part;
// a reader that stops early has verified nothing past where it stopped.
func NewSetReader(ctx context.Context, g ObjectGetter, manifestKey string, m *Manifest) io.Reader {
	return &setReader{ctx: ctx, g: g, prefix: SetPrefix(manifestKey), parts: m.Parts}
}

type setReader struct {
	ctx    context.Context
	g      ObjectGetter
	prefix string
	parts  []Part
	i      int           // the part being read
	body   io.ReadCloser // nil between parts
	sum    hash.Hash
	n      int64
	err    error // sticky
}

func (s *setReader) Read(p []byte) (int, error) {
	for s.err == nil {
		if s.i == len(s.parts) {
			s.err = io.EOF
			break
		}
		part := s.parts[s.i]
		if s.body == nil {
			body, err := s.g.GetObject(s.ctx, s.prefix+part.Name)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					s.err = partErr(part, fmt.Errorf("backup set %s: part %s is missing", s.prefix, part.Name))
				} else {
					s.err = partErr(part, fmt.Errorf("backup set %s: part %s: %w", s.prefix, part.Name, err))
				}
				break
			}
			s.body, s.sum, s.n = body, sha256.New(), 0
		}
		// Read one byte past the recorded size, so a longer part is caught.
		if rest := part.Size + 1 - s.n; int64(len(p)) > rest {
			p = p[:rest]
		}
		n, err := s.body.Read(p)
		s.n += int64(n)
		s.sum.Write(p[:n])
		switch {
		case s.n > part.Size:
			s.err = partErr(part, fmt.Errorf("backup set %s: part %s is longer than the %d bytes the manifest records",
				s.prefix, part.Name, part.Size))
			return 0, s.closePart()
		case err == io.EOF:
			if cerr := s.endPart(part); cerr != nil {
				return 0, cerr
			}
		case err != nil:
			s.err = partErr(part, fmt.Errorf("backup set %s: read part %s: %w", s.prefix, part.Name, err))
			_ = s.closePart()
			return 0, s.err
		}
		if n > 0 {
			return n, nil
		}
	}
	return 0, s.err
}

// endPart checks a fully read part against the manifest and moves on.
func (s *setReader) endPart(part Part) error {
	_ = s.closePart()
	if s.n != part.Size {
		s.err = partErr(part, fmt.Errorf("backup set %s: part %s is %d bytes, the manifest records %d",
			s.prefix, part.Name, s.n, part.Size))
		return s.err
	}
	if got := hex.EncodeToString(s.sum.Sum(nil)); got != part.SHA256 {
		s.err = partErr(part, fmt.Errorf("backup set %s: part %s has sha256 %s, the manifest records %s",
			s.prefix, part.Name, got, part.SHA256))
		return s.err
	}
	s.i++
	return nil
}

func partErr(part Part, err error) error { return &PartError{Part: part.Name, Err: err} }

func (s *setReader) closePart() error {
	if s.body != nil {
		_ = s.body.Close()
		s.body = nil
	}
	return s.err
}

// SetDeletionOrder orders the deletion of an expired set: the manifest first,
// so a half-deleted set can never pass as complete, then every other object
// listed under the set's prefix. A manifest already gone is not listed again.
func SetDeletionOrder(manifestKey string, listed []string) []string {
	var out, rest []string
	for _, k := range listed {
		if k == manifestKey {
			out = append(out, k)
		} else {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}
