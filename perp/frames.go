package perp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strconv"
)

// FrameReport describes the contiguous prefix of one operator-selected
// batch file. It intentionally cannot be converted into a coverage proof:
// heights alone say nothing about event completeness or settlement.
type FrameReport struct {
	Scope     string `json:"scope"`
	From      uint64 `json:"from"`
	To        uint64 `json:"to"`
	Frames    uint64 `json:"frames"`
	Empty     uint64 `json:"empty_frames"`
	Events    uint64 `json:"event_rows"`
	PrefixEnd uint64 `json:"prefix_end,omitzero"`
	Line      uint64 `json:"problem_line,omitzero"`
	Expected  uint64 `json:"expected_height,omitzero"`
	Observed  uint64 `json:"observed_height,omitzero"`
	Digest    string `json:"input_digest,omitempty"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`
	Answer    string `json:"answer"`
}

const maxLine = 8 << 20
const maxFile = 1 << 30

var ErrFrames = errors.New("perp scan: specify an inclusive range of 1 to 100000 positive heights and a readable batch file")

func (r FrameReport) stop(reason, text string, observed uint64) FrameReport {
	r.Status, r.Reason, r.Answer = "review", reason, text
	r.Line, r.Observed = r.Frames+1, observed
	if r.From+r.Frames <= r.To {
		r.Expected = r.From + r.Frames
	}
	return r
}

// ScanFrames reads only one bounded line at a time. Callers supply both
// boundaries independently of the file, so missing prefixes and suffixes
// cannot be hidden by inferring a range from the first and last rows.
// Require a line terminator even for valid JSON at the end of an active
// file. A partially flushed record must not look like a committed frame.
func ScanFrames(ctx context.Context, input io.Reader, from, to uint64) (FrameReport, error) {
	if from == 0 || to < from || to >= 1<<53 || to-from >= 100000 {
		return FrameReport{}, ErrFrames
	}
	report := FrameReport{Scope: "frame_shape_only", From: from, To: to}
	hash := sha256.New()
	src := bufio.NewReaderSize(io.LimitReader(input, maxFile+1), maxLine)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return FrameReport{}, err
		}
		line, err := src.ReadSlice('\n')
		size += int64(len(line))
		switch {
		case size > maxFile || err == bufio.ErrBufferFull:
			return report.stop("scan_limit", "文件或单帧超过检查上限。请在完整块边界重新切分，保留原文。", 0), nil
		case err == io.EOF && len(line) > 0:
			return report.stop("unterminated_frame", "尾行没有换行符。请确认写入与轮转完成，再检查封存副本。", 0), nil
		case err == io.EOF:
			if report.PrefixEnd != to {
				return report.stop("short_window", "读取结束时尚未到达指定末块。核对后续文件和原始范围。", 0), nil
			}
			report.Status, report.Reason = "done", "frames_contiguous"
			report.Answer = "指定区间内每个高度顺序出现一次。仅检查外层帧，未证明事件完整、时钟准确或账户一致。"
			report.Digest = hex.EncodeToString(hash.Sum(nil))
			return report, nil
		case err != nil:
			return FrameReport{}, ErrFrames
		}
		h, count, ok := frame(line)
		if !ok {
			return report.stop("invalid_frame", "无法解析按块输出的四个字段。核对节点版本、启动参数和原始行。", 0), nil
		}
		expected := from + report.Frames
		switch {
		case h < from || h > to:
			return report.stop("outside_window", "发现范围以外的帧。先核对轮转边界和取样区间。", h), nil
		case h == report.PrefixEnd:
			return report.stop("repeated_height", "相邻帧高度相同。确认是否为逐事件模式、重放或内容冲突，先保留两份记录。", h), nil
		case h < expected:
			return report.stop("height_regressed", "高度倒退。请查拼接顺序、重复导入和节点切换。", h), nil
		case h > expected:
			return report.stop("frame_gap", "当前文件跳过预期高度。核对是否写空帧、文件轮转及另一节点，暂不判定链上丢失。", h), nil
		}
		hash.Write(line)
		report.PrefixEnd = h
		report.Frames++
		report.Events += count
		if count == 0 {
			report.Empty++
		}
	}
}

// Inspect only the envelope. A token decoder rejects duplicate keys and
// malformed subtrees without building a map of potentially sensitive rows.
// Timestamps are opaque strings: there is no reliable cross-host clock here.
func frame(line []byte) (uint64, uint64, bool) {
	d := jsontext.NewDecoder(bytes.NewReader(line))
	if t, err := d.ReadToken(); err != nil || t.Kind() != '{' {
		return 0, 0, false
	}
	var h, n uint64
	for range 4 {
		key, err := d.ReadToken()
		if err != nil || key.Kind() != '"' {
			return 0, 0, false
		}
		switch key.String() {
		case "block_number":
			v, err := d.ReadValue()
			if err != nil {
				return 0, 0, false
			}
			h, err = strconv.ParseUint(string(v), 10, 53)
			if err != nil || h == 0 {
				return 0, 0, false
			}
		case "local_time", "block_time":
			stamp, err := d.ReadToken()
			if err != nil || stamp.Kind() != '"' || len(stamp.String()) == 0 || len(stamp.String()) > 64 {
				return 0, 0, false
			}
		case "events":
			if t, err := d.ReadToken(); err != nil || t.Kind() != '[' {
				return 0, 0, false
			}
			for d.PeekKind() != ']' {
				k := d.PeekKind()
				if k != '[' && k != '{' || d.SkipValue() != nil {
					return 0, 0, false
				}
				n++
			}
			if _, err := d.ReadToken(); err != nil {
				return 0, 0, false
			}
		default:
			return 0, 0, false
		}
	}
	if t, err := d.ReadToken(); err != nil || t.Kind() != '}' {
		return 0, 0, false
	}
	_, err := d.ReadToken()
	return h, n, err == io.EOF
}
