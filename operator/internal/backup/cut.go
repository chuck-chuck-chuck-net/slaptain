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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"sort"
	"strings"
)

// PartName is the object name of the i-th part, counted from 1.
func PartName(i int) string { return fmt.Sprintf("part-%04d.ldif.gz", i) }

// CutResult is what the cutter learned while cutting: the parts it wrote and
// the LDIF's own facts.
type CutResult struct {
	Parts      []Part
	EntryCount int64
	LDIFBytes  int64
	// ContextCSN is the artifact's own position in the replication timeline:
	// per serverID, the newest of the suffix entry's contextCSN (slapcat writes
	// the suffix entry first), the newest entryCSN in the dump and the floor
	// (CutWithFloor), ordered by serverID. The persisted contextCSN alone
	// trails the entries until syncprov's next checkpoint; the entries alone
	// miss a serverID whose entries were all deleted; and neither shows a
	// delete since the last checkpoint, which only the floor carries. Empty
	// when there is neither a persisted contextCSN nor a floor: a database
	// without syncprov.
	ContextCSN []string
}

// cutSlack covers what a gzip member adds beyond its deflate blocks (a 10-byte
// header, an 8-byte trailer, the final block and a flush marker), generously.
const cutSlack = 128

// worstCase bounds what n more input bytes can add to a part, its flush
// included: deflate emits no more than a stored block per 64 KiB of input,
// 5 bytes of header each, and the member's own overhead is in cutSlack.
func worstCase(n int64) int64 { return n + n/1024 + cutSlack }

// Cut reads LDIF from r and writes it as parts, each a complete gzip member of
// at most partSize compressed bytes, through create (called once per part,
// with the part's name). The concatenation of the parts decompresses to r's
// bytes exactly. An empty input still produces one (empty) part.
//
// The input is fed in chunks and the compressor flushed after each, so the
// bytes a part holds are known exactly between chunks; a chunk goes into the
// current part only if even its incompressible worst case still fits. A flush
// costs a few bytes and keeps the compression window, so it costs little ratio.
func Cut(r io.Reader, partSize int64, create func(name string) (io.WriteCloser, error)) (CutResult, error) {
	return CutWithFloor(r, partSize, nil, create)
}

// CutWithFloor is Cut with a floor under the dump's position: the source's
// live contextCSN, read from the running slapd before the dump began, so the
// dump holds everything up to it. It is the one source that shows a delete
// made since syncprov's last checkpoint.
func CutWithFloor(r io.Reader, partSize int64, floor []string, create func(name string) (io.WriteCloser, error)) (CutResult, error) {
	if partSize < MinPartSize {
		return CutResult{}, fmt.Errorf("partSize %d is below the minimum %d", partSize, MinPartSize)
	}
	buf := make([]byte, min(int64(1<<20), (partSize-cutSlack)/2))
	var (
		res   CutResult
		stats ldifStats
		cur   *partWriter
	)
	finish := func() error {
		p, err := cur.close()
		cur = nil
		if err != nil {
			return err
		}
		res.Parts = append(res.Parts, p)
		return nil
	}
	for {
		n, rerr := io.ReadFull(r, buf)
		if n > 0 {
			stats.observe(buf[:n])
			if cur != nil && cur.out.n+worstCase(int64(n)) > partSize {
				if err := finish(); err != nil {
					return res, err
				}
			}
			if cur == nil {
				var err error
				if cur, err = newPartWriter(PartName(len(res.Parts)+1), create); err != nil {
					return res, err
				}
			}
			if err := cur.write(buf[:n]); err != nil {
				return res, err
			}
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			break
		}
		if rerr != nil {
			if cur != nil {
				_, _ = cur.close()
			}
			return res, fmt.Errorf("read dump: %w", rerr)
		}
	}
	if cur == nil {
		var err error
		if cur, err = newPartWriter(PartName(1), create); err != nil {
			return res, err
		}
	}
	if err := finish(); err != nil {
		return res, err
	}
	stats.end()
	res.EntryCount, res.LDIFBytes, res.ContextCSN = stats.entries, stats.bytes, stats.position(floor)
	return res, nil
}

// partWriter is one part being written: gzip into a counting, hashing writer.
type partWriter struct {
	name string
	dst  io.WriteCloser
	out  countingHash
	zw   *gzip.Writer
}

func newPartWriter(name string, create func(string) (io.WriteCloser, error)) (*partWriter, error) {
	dst, err := create(name)
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", name, err)
	}
	pw := &partWriter{name: name, dst: dst, out: countingHash{w: dst, h: sha256.New()}}
	pw.zw = gzip.NewWriter(&pw.out)
	return pw, nil
}

func (pw *partWriter) write(p []byte) error {
	if _, err := pw.zw.Write(p); err != nil {
		return fmt.Errorf("write %s: %w", pw.name, err)
	}
	if err := pw.zw.Flush(); err != nil {
		return fmt.Errorf("write %s: %w", pw.name, err)
	}
	return nil
}

func (pw *partWriter) close() (Part, error) {
	zerr := pw.zw.Close()
	cerr := pw.dst.Close()
	if zerr != nil {
		return Part{}, fmt.Errorf("write %s: %w", pw.name, zerr)
	}
	if cerr != nil {
		return Part{}, fmt.Errorf("close %s: %w", pw.name, cerr)
	}
	return Part{Name: pw.name, Size: pw.out.n, SHA256: hex.EncodeToString(pw.out.h.Sum(nil))}, nil
}

// countingHash passes writes through, counting and hashing what was written.
type countingHash struct {
	w io.Writer
	h hash.Hash
	n int64
}

func (c *countingHash) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	c.h.Write(p[:n])
	return n, err
}

// ldifStats counts LDIF bytes and entries, reads the first entry's contextCSN
// and the newest entryCSN per serverID, across arbitrary read boundaries. An
// entry starts with a line "dn:"; slapcat writes the suffix entry first and
// ends each entry with an empty line.
type ldifStats struct {
	bytes, entries int64
	contextCSN     []string
	newestEntryCSN map[string]string // serverID → newest entryCSN
	line           []byte            // the current line's first maxStatLine bytes
	firstDone      bool              // the first entry has ended
}

// position merges the persisted contextCSN, the entries' newest CSNs and floor:
// per serverID the newest one, ordered by serverID. CSNs of one serverID
// compare as strings, their fields being fixed-width. Empty when the suffix
// entry had no contextCSN and there is no floor: such a database is in no
// replication timeline.
func (s *ldifStats) position(floor []string) []string {
	if len(s.contextCSN) == 0 && len(floor) == 0 {
		return nil
	}
	newest := map[string]string{}
	keep := func(csn string) {
		sid, ok := csnServerID(csn)
		if !ok {
			return
		}
		if csn > newest[sid] {
			newest[sid] = csn
		}
	}
	for _, c := range s.contextCSN {
		keep(c)
	}
	for _, c := range s.newestEntryCSN {
		keep(c)
	}
	for _, c := range floor {
		keep(c)
	}
	sids := make([]string, 0, len(newest))
	for sid := range newest {
		sids = append(sids, sid)
	}
	sort.Strings(sids)
	out := make([]string, 0, len(sids))
	for _, sid := range sids {
		out = append(out, newest[sid])
	}
	return out
}

// csnServerID is the serverID field of a CSN, time#count#sid#mod.
func csnServerID(csn string) (string, bool) {
	f := strings.Split(csn, "#")
	if len(f) != 4 || f[2] == "" {
		return "", false
	}
	return f[2], true
}

// maxStatLine is how much of a line is kept: enough to recognise "dn:" and a
// contextCSN value, which is all that is read.
const maxStatLine = 256

func (s *ldifStats) observe(p []byte) {
	s.bytes += int64(len(p))
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		seg := p
		if i >= 0 {
			seg = p[:i]
		}
		if room := maxStatLine - len(s.line); room > 0 {
			s.line = append(s.line, seg[:min(room, len(seg))]...)
		}
		if i < 0 {
			return
		}
		s.endLine()
		p = p[i+1:]
	}
}

// end accounts for a last line without a newline.
func (s *ldifStats) end() {
	if len(s.line) > 0 {
		s.endLine()
	}
}

func (s *ldifStats) endLine() {
	line := bytes.TrimSuffix(s.line, []byte("\r"))
	s.line = s.line[:0]
	switch {
	case bytes.HasPrefix(line, []byte("dn:")):
		s.entries++
	case bytes.HasPrefix(line, []byte("entryCSN: ")):
		csn := strings.TrimSpace(string(line[len("entryCSN: "):]))
		if sid, ok := csnServerID(csn); ok {
			if s.newestEntryCSN == nil {
				s.newestEntryCSN = map[string]string{}
			}
			if csn > s.newestEntryCSN[sid] {
				s.newestEntryCSN[sid] = csn
			}
		}
	case s.firstDone || s.entries == 0:
	case len(line) == 0:
		s.firstDone = true
	case bytes.HasPrefix(line, []byte("contextCSN: ")):
		s.contextCSN = append(s.contextCSN, strings.TrimSpace(string(line[len("contextCSN: "):])))
	}
}
