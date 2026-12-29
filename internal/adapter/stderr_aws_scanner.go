// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package adapter

import "bytes"

const (
	// maxAWSTimingScanBytes bounds total stderr bytes the streaming
	// AWS timing scanner inspects per satellite invocation (512 KiB)
	// while the raw stderr capture stays capped separately. A large
	// multi-region AWS claim prints posture lines last, past any
	// small raw tail buffer.
	maxAWSTimingScanBytes = 512 * 1024
	// maxAWSTimingScanLines bounds total stderr lines the scanner
	// inspects per invocation.
	maxAWSTimingScanLines = 2048
)

// awsKind is the collector kind whose stderr carries timing records.
const awsKind = "aws"

// stderrCapture tees satellite stderr into the bounded raw ring and,
// for aws claims only, into the bounded streaming AWS timing scanner.
// Non-aws claims leave the scanner nil and never scan.
type stderrCapture struct {
	buf        *ringBuffer
	awsScanner *awsTimingStderrScanner
}

// newStderrCapture builds the tee for one collector call.
func newStderrCapture(collectorKind string, limit int64) *stderrCapture {
	c := &stderrCapture{buf: newRingBuffer(limit)}
	if collectorKind == awsKind {
		c.awsScanner = newAWSTimingStderrScanner()
	}
	return c
}

// Write feeds both sinks; the scanner never errors.
func (c *stderrCapture) Write(payload []byte) (int, error) {
	n, err := c.buf.Write(payload)
	if c.awsScanner != nil {
		_, _ = c.awsScanner.Write(payload)
	}
	return n, err
}

// Bytes returns the kept raw tail.
func (c *stderrCapture) Bytes() []byte { return c.buf.Bytes() }

// Truncated reports whether the raw ring discarded input.
func (c *stderrCapture) Truncated() bool { return c.buf.Truncated() }

// Total returns every byte offered to the raw ring.
func (c *stderrCapture) Total() int64 { return c.buf.Total() }

// awsTimings seals the scanner and returns its aggregate, or nil for
// non-aws claims and aws claims with no timing signal.
func (c *stderrCapture) awsTimings() *AWSReadTimings {
	if c.awsScanner == nil {
		return nil
	}
	return c.awsScanner.Timings()
}

// awsTimingStderrScanner streams satellite stderr line-by-line in
// O(1) memory (one maxStderrRecordBytes line buffer plus the bounded
// static service map) up to its byte and line caps. Past either cap
// it discards further input and reports truncation.
//
// Single-writer contract: not safe for concurrent use. One writer
// feeds every chunk (the exec stderr copy goroutine), and Timings is
// called only after writes finish. Timings seals the scanner: later
// Write calls return (len(p), nil) without mutating state.
type awsTimingStderrScanner struct {
	maxBytes       int64
	maxLines       int
	bytesScanned   int64
	linesScanned   int
	truncated      bool
	finished       bool
	lineBuf        []byte
	lineOversize   bool
	serviceTotals  map[string]int64
	posture        *AWSPostureReadFigures
	droppedRecords int64
}

// newAWSTimingStderrScanner builds a scanner with the production caps.
func newAWSTimingStderrScanner() *awsTimingStderrScanner {
	return newBoundedAWSTimingStderrScanner(maxAWSTimingScanBytes, maxAWSTimingScanLines)
}

// newBoundedAWSTimingStderrScanner builds a scanner with explicit caps.
func newBoundedAWSTimingStderrScanner(maxBytes int64, maxLines int) *awsTimingStderrScanner {
	return &awsTimingStderrScanner{maxBytes: maxBytes, maxLines: maxLines}
}

// matchesAWSTimingPrefilter reports whether a line (or its first
// maxStderrRecordBytes prefix) contains a canonical timing token.
// Dropped counts only prefilter-matched lines; oversize lines whose
// token sits past the prefix still fail closed without relaying.
func matchesAWSTimingPrefilter(line []byte) bool {
	return bytes.Contains(line, awsServiceReadToken) || bytes.Contains(line, awsPostureReadToken)
}

// Write consumes one stderr chunk within the scan caps. It never
// returns an error so a child cannot stall on a broken stderr pipe.
func (s *awsTimingStderrScanner) Write(p []byte) (int, error) {
	n := len(p)
	if n == 0 || s.truncated || s.finished {
		return n, nil
	}
	for len(p) > 0 {
		if s.bytesScanned >= s.maxBytes {
			s.markTruncated()
			return n, nil
		}
		if len(s.lineBuf) == 0 && !s.lineOversize && s.linesScanned >= s.maxLines {
			s.markTruncated()
			return n, nil
		}
		remaining := s.maxBytes - s.bytesScanned
		chunk := p
		hitByteCap := false
		if int64(len(chunk)) > remaining {
			chunk = chunk[:remaining]
			hitByteCap = true
		}
		if nl := bytes.IndexByte(chunk, '\n'); nl >= 0 {
			s.appendToLine(chunk[:nl])
			s.bytesScanned += int64(nl + 1)
			s.finishLine()
			p = p[nl+1:]
			continue
		}
		s.appendToLine(chunk)
		s.bytesScanned += int64(len(chunk))
		if hitByteCap {
			s.markTruncated()
			return n, nil
		}
		return n, nil
	}
	return n, nil
}

// appendToLine keeps at most the first maxStderrRecordBytes of the
// current line, flagging longer lines oversize.
func (s *awsTimingStderrScanner) appendToLine(segment []byte) {
	if s.lineOversize || len(segment) == 0 {
		return
	}
	room := maxStderrRecordBytes - len(s.lineBuf)
	if len(segment) > room {
		s.lineBuf = append(s.lineBuf, segment[:room]...)
		s.lineOversize = true
		return
	}
	s.lineBuf = append(s.lineBuf, segment...)
}

// finishLine evaluates the buffered line (or its prefix when
// oversize) and resets the line state.
func (s *awsTimingStderrScanner) finishLine() {
	s.linesScanned++
	if s.lineOversize {
		if matchesAWSTimingPrefilter(s.lineBuf) {
			s.droppedRecords = saturatingAddInt64(s.droppedRecords, 1)
		}
	} else if len(s.lineBuf) > 0 && matchesAWSTimingPrefilter(s.lineBuf) {
		if parsed, ok := parseAWSReadTimingLine(s.lineBuf); ok {
			s.recordParsed(parsed)
		} else {
			s.droppedRecords = saturatingAddInt64(s.droppedRecords, 1)
		}
	}
	s.lineBuf = s.lineBuf[:0]
	s.lineOversize = false
}

// recordParsed folds one validated record into the running totals.
func (s *awsTimingStderrScanner) recordParsed(parsed parsedAWSTimingLine) {
	if parsed.isPosture {
		if s.posture == nil {
			s.posture = &AWSPostureReadFigures{}
		}
		s.posture.DurationMS = saturatingAddInt64(s.posture.DurationMS, parsed.durationMS)
		s.posture.CoveragePages = saturatingAddInt64(s.posture.CoveragePages, parsed.coveragePages)
		s.posture.FindingPages = saturatingAddInt64(s.posture.FindingPages, parsed.findingPages)
		s.posture.Rows = saturatingAddInt64(s.posture.Rows, parsed.rows)
		return
	}
	if s.serviceTotals == nil {
		s.serviceTotals = make(map[string]int64, 8)
	}
	s.serviceTotals[parsed.service] = saturatingAddInt64(s.serviceTotals[parsed.service], parsed.durationMS)
}

// markTruncated seals scanning past a cap and drops the partial line.
func (s *awsTimingStderrScanner) markTruncated() {
	s.truncated = true
	s.lineBuf = s.lineBuf[:0]
	s.lineOversize = false
}

// Timings finalizes any unterminated trailing line within the caps,
// seals the scanner, and returns the aggregate, or nil when no valid
// record, dropped record, or truncation occurred.
func (s *awsTimingStderrScanner) Timings() *AWSReadTimings {
	if !s.finished {
		s.finished = true
		if !s.truncated && (len(s.lineBuf) > 0 || s.lineOversize) {
			s.finishLine()
		}
	}
	if len(s.serviceTotals) == 0 && s.posture == nil && s.droppedRecords == 0 && !s.truncated {
		return nil
	}
	var posture *AWSPostureReadFigures
	if s.posture != nil {
		p := *s.posture
		posture = &p
	}
	return &AWSReadTimings{
		Services:       sortedAWSServiceTimings(s.serviceTotals),
		Posture:        posture,
		DroppedRecords: s.droppedRecords,
		Truncated:      s.truncated,
	}
}
