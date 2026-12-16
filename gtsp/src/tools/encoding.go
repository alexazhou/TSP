package tools

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"gTSP/src/api"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

const (
	maxTextFileBytes = 16 * 1024 * 1024 // 16MB，read_file 与 edit 共用
	maxLineRunes     = 2000             // read_file 单行最多展示 2000 字符
)

const supportedEncodingsList = "utf-8, utf-16le, utf-16be, gbk (alias: gb2312), gb18030, windows-1252 (alias: cp1252), iso-8859-1 (alias: latin1)"

type textEncoding struct {
	Name   string
	isUTF8 bool
	enc    encoding.Encoding
}

func normalizeEncodingName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '-' || c == '_' || c == ' ' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// resolveEncoding parses and normalizes an encoding name against the supported whitelist.
// Empty string defaults to utf-8. Bare "utf-16" is rejected to avoid ambiguous BOM handling.
func resolveEncoding(name string) (textEncoding, error) {
	if name == "" {
		return textEncoding{Name: "utf-8", isUTF8: true}, nil
	}
	switch normalizeEncodingName(name) {
	case "utf8":
		return textEncoding{Name: "utf-8", isUTF8: true}, nil
	case "utf16le":
		return textEncoding{
			Name: "utf-16le",
			enc:  unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM),
		}, nil
	case "utf16be":
		return textEncoding{
			Name: "utf-16be",
			enc:  unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM),
		}, nil
	case "gbk", "gb2312":
		return textEncoding{
			Name: "gbk",
			enc:  simplifiedchinese.GBK,
		}, nil
	case "gb18030":
		return textEncoding{
			Name: "gb18030",
			enc:  simplifiedchinese.GB18030,
		}, nil
	case "windows1252", "cp1252":
		return textEncoding{
			Name: "windows-1252",
			enc:  charmap.Windows1252,
		}, nil
	case "iso88591", "latin1":
		return textEncoding{
			Name: "iso-8859-1",
			enc:  charmap.ISO8859_1,
		}, nil
	default:
		return textEncoding{}, typedErr(
			api.ErrInvalidParams,
			"unsupported encoding %q; supported encodings: %s",
			name, supportedEncodingsList,
		)
	}
}

// decodeStrict decodes raw bytes into valid UTF-8 using enc.
// For UTF-8, it validates without copying. For other encodings, it verifies
// lossless round-trip (encode(decode(raw)) == raw) before returning.
func decodeStrict(raw []byte, enc textEncoding) ([]byte, error) {
	if enc.isUTF8 {
		if !utf8.Valid(raw) {
			return nil, typedErr(
				api.ErrUnsupportedFormat,
				"file is not valid utf-8; specify 'encoding' (supported: %s) or convert with 'iconv'",
				supportedEncodingsList,
			)
		}
		return raw, nil
	}

	decoded, _, err := transform.Bytes(enc.enc.NewDecoder(), raw)
	if err != nil {
		return nil, typedErr(
			api.ErrUnsupportedFormat,
			"failed to decode file as %s: %v; specify the correct 'encoding' or convert with 'iconv -f %s -t utf-8 <file>'",
			enc.Name, err, enc.Name,
		)
	}

	reencoded, _, err := transform.Bytes(enc.enc.NewEncoder(), decoded)
	if err != nil || !bytes.Equal(reencoded, raw) {
		return nil, typedErr(
			api.ErrUnsupportedFormat,
			"file cannot be losslessly decoded as %s (round-trip check failed); specify the correct 'encoding' or convert with 'iconv -f %s -t utf-8 <file>'",
			enc.Name, enc.Name,
		)
	}

	return decoded, nil
}

// encodeStrict encodes a UTF-8 string into raw bytes using enc.
// Returns protocol/invalid_params naming the offending character if it cannot be represented.
func encodeStrict(s string, enc textEncoding) ([]byte, error) {
	if enc.isUTF8 {
		return []byte(s), nil
	}

	encoded, n, err := transform.Bytes(enc.enc.NewEncoder(), []byte(s))
	if err != nil {
		if n >= 0 && n < len(s) {
			r, _ := utf8.DecodeRuneInString(s[n:])
			return nil, typedErr(
				api.ErrInvalidParams,
				"cannot encode character %q (U+%04X) as %s",
				r, r, enc.Name,
			)
		}
		return nil, typedErr(
			api.ErrInvalidParams,
			"cannot encode content as %s: %v",
			enc.Name, err,
		)
	}

	return encoded, nil
}
