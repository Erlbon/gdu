package lean

import (
	"bufio"
	"io"
	"strconv"
	"unicode/utf8"
)

// Header is the meta of an export, the third item of its top level array.
type Header struct {
	Progver   string
	Timestamp int64
	// Source says how the tree was scanned ("mft" or "walk"); it is written
	// as ianitor_source, which other readers ignore.
	Source string
	// Types are the disk usage and number of files by extension, written as
	// ianitor_types: {".mp4":[dsize,count],...} in this order.
	Types []TypeTotal
}

// WriteJSON writes the tree below root, finished with Finish, as gdu and ncdu
// read it: [1,2,{meta},[{root dir},entries...]]. rootPath names the top
// directory. A directory carries its totals under gdu_asize, gdu_dsize and
// items, as gdu writes them, and its number of files under count. The small
// files of a directory are one ordinary file entry, named LumpName and marked
// "ianitor_lump":true, with their number under count.
//
// The output is written as the tree is walked, through a buffer of its own,
// so no second copy of the tree is held.
func WriteJSON(w io.Writer, root *Dir, rootPath string, h Header) error {
	jw := &jsonWriter{w: bufio.NewWriterSize(w, 256<<10)}
	b := jw.buf[:0]
	b = append(b, `[1,2,{"progname":"gdu","progver":`...)
	b = appendString(b, h.Progver)
	b = append(b, `,"timestamp":`...)
	b = strconv.AppendInt(b, h.Timestamp, 10)
	if h.Source != "" {
		b = append(b, `,"ianitor_source":`...)
		b = appendString(b, h.Source)
	}
	if h.Types != nil {
		b = append(b, `,"ianitor_types":{`...)
		for i, t := range h.Types {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendString(b, t.Ext)
			b = append(b, ":["...)
			b = strconv.AppendInt(b, t.Dsize, 10)
			b = append(b, ',')
			b = strconv.AppendInt(b, t.Count, 10)
			b = append(b, ']')
		}
		b = append(b, '}')
	}
	b = append(b, "},\n"...)
	jw.flush(b)
	jw.dir(root, rootPath)
	jw.flush(append(jw.buf[:0], "]\n"...))
	if jw.err != nil {
		return jw.err
	}
	return jw.w.Flush()
}

type jsonWriter struct {
	w   *bufio.Writer
	buf []byte
	err error
}

func (jw *jsonWriter) flush(b []byte) {
	if jw.err == nil {
		_, jw.err = jw.w.Write(b)
	}
	jw.buf = b[:0]
}

func (jw *jsonWriter) dir(d *Dir, name string) {
	if jw.err != nil {
		return
	}
	b := jw.buf[:0]
	b = append(b, `[{"name":`...)
	b = appendString(b, name)
	b = append(b, `,"gdu_asize":`...)
	b = strconv.AppendInt(b, d.Asize, 10)
	b = append(b, `,"gdu_dsize":`...)
	b = strconv.AppendInt(b, d.Dsize, 10)
	b = append(b, `,"items":`...)
	b = strconv.AppendInt(b, d.Items, 10)
	b = append(b, `,"count":`...)
	b = strconv.AppendInt(b, d.Count, 10)
	if d.ReadError {
		b = append(b, `,"read_error":true`...)
	}
	b = append(b, '}')
	if d.Small.Count > 0 {
		b = append(b, ",\n"...)
		b = append(b, `{"name":`...)
		b = appendString(b, LumpName)
		b = appendSizes(b, d.Small.Asize, d.Small.Dsize)
		b = append(b, `,"ianitor_lump":true,"count":`...)
		b = strconv.AppendInt(b, d.Small.Count, 10)
		b = append(b, '}')
	}
	for _, f := range d.Files {
		b = append(b, ",\n"...)
		b = append(b, `{"name":`...)
		b = appendString(b, f.Name)
		b = appendSizes(b, f.Asize, f.Dsize)
		b = append(b, '}')
		if len(b) > 32<<10 {
			jw.flush(b)
			b = jw.buf[:0]
		}
	}
	jw.flush(b)
	for _, sub := range d.Dirs {
		jw.flush(append(jw.buf[:0], ",\n"...))
		jw.dir(sub, sub.Name)
	}
	jw.flush(append(jw.buf[:0], ']'))
}

func appendSizes(b []byte, asize, dsize int64) []byte {
	b = append(b, `,"asize":`...)
	b = strconv.AppendInt(b, asize, 10)
	b = append(b, `,"dsize":`...)
	return strconv.AppendInt(b, dsize, 10)
}

const hexDigits = "0123456789abcdef"

// appendString appends s as a JSON string. Bytes that are not UTF-8 become
// U+FFFD, as encoding/json writes them.
func appendString(b []byte, s string) []byte {
	b = append(b, '"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch {
			case c == '"' || c == '\\':
				b = append(b, '\\', c)
			case c < 0x20:
				switch c {
				case '\n':
					b = append(b, '\\', 'n')
				case '\r':
					b = append(b, '\\', 'r')
				case '\t':
					b = append(b, '\\', 't')
				default:
					b = append(b, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xF])
				}
			default:
				b = append(b, c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			b = append(b, `�`...)
		case r == ' ' || r == ' ':
			// valid JSON, but not valid JavaScript in older readers
			b = append(b, '\\', 'u', '2', '0', '2', hexDigits[r&0xF])
		default:
			b = append(b, s[i:i+size]...)
		}
		i += size
	}
	return append(b, '"')
}
