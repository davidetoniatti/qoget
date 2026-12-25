package tag

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bogem/id3v2/v2"
	"github.com/go-flac/go-flac"
)

// Identifiers reads the ISRC and the barcode a file is tagged with, "" for one it does not
// carry, without reading the audio.
func Identifiers(path string) (isrc, upc string, err error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".flac":
		isrc, upc, err = flacIdentifiers(path)
	case ".mp3":
		isrc, upc, err = mp3Identifiers(path)
	default:
		return "", "", fmt.Errorf("tag: %s: unsupported file type", path)
	}
	if err != nil {
		return "", "", fmt.Errorf("tag: read %s: %w", path, err)
	}
	return isrc, upc, nil
}

func flacIdentifiers(path string) (isrc, upc string, err error) {
	file, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = file.Close() }()
	f, err := flac.ParseMetadata(file)
	if err != nil {
		return "", "", err
	}
	for _, block := range f.Meta {
		if block.Type != flac.VorbisComment {
			continue
		}
		for _, comment := range vorbisComments(block.Data) {
			key, value, _ := strings.Cut(comment, "=")
			switch strings.ToUpper(key) {
			case "ISRC":
				isrc = value
			case "BARCODE":
				upc = value
			}
		}
	}
	return isrc, upc, nil
}

// vorbisComments lists the comments that are whole. flacvorbis allocates whatever lengths the
// block claims, and this one may come from a damaged file that is not this program's.
func vorbisComments(data []byte) []string {
	next := func() (string, bool) {
		if len(data) < 4 {
			return "", false
		}
		length := uint64(binary.LittleEndian.Uint32(data))
		if length > uint64(len(data)-4) {
			return "", false
		}
		value := string(data[4 : 4+length])
		data = data[4+length:]
		return value, true
	}
	// The vendor string comes first, then the number of comments.
	if _, ok := next(); !ok || len(data) < 4 {
		return nil
	}
	data = data[4:]
	var comments []string
	for comment, ok := next(); ok; comment, ok = next() {
		comments = append(comments, comment)
	}
	return comments
}

func mp3Identifiers(path string) (isrc, upc string, err error) {
	tag, err := id3v2.Open(path, id3v2.Options{Parse: true, ParseFrames: []string{"TSRC", "TXXX"}})
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tag.Close() }()
	for _, frame := range tag.GetFrames("TXXX") {
		if text, ok := frame.(id3v2.UserDefinedTextFrame); ok && strings.EqualFold(text.Description, "BARCODE") {
			upc = text.Value
		}
	}
	return tag.GetTextFrame("TSRC").Text, upc, nil
}
