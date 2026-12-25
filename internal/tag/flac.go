package tag

import (
	"os"

	"github.com/go-flac/flacpicture"
	"github.com/go-flac/flacvorbis"
	"github.com/go-flac/go-flac"
)

// maxBlockLength is what the 24-bit length of a metadata block can say. go-flac drops the
// higher bits without an error, which corrupts the file.
const maxBlockLength = 1<<24 - 1

// writeFLAC replaces the Vorbis comment and picture blocks and saves the file. go-flac's Save
// truncates its target before writing, so it never gets the track itself: a partial file under
// the final name would pass for a finished download on the next run.
func writeFLAC(path string, t *Tags) error {
	f, err := flac.ParseFile(path)
	if err != nil {
		return err
	}

	comment := flacvorbis.New()
	set := func(key, value string) {
		if value != "" {
			_ = comment.Add(key, value)
		}
	}
	set("TITLE", t.Title)
	set("ARTIST", t.Artist)
	set("ALBUM", t.Album)
	set("ALBUMARTIST", t.AlbumArtist)
	set("COMPOSER", t.Composer)
	set("GENRE", t.Genre)
	set("DATE", t.Date)
	set("YEAR", t.Year())
	set("LABEL", t.Label)
	set("ORGANIZATION", t.Label)
	set("COPYRIGHT", t.Copyright)
	set("ISRC", t.ISRC)
	set("BARCODE", t.UPC)
	set("TRACKNUMBER", itoa(t.TrackNumber))
	// Both spellings of the totals, since readers in the wild expect either.
	set("TRACKTOTAL", itoa(t.TrackTotal))
	set("TOTALTRACKS", itoa(t.TrackTotal))
	set("DISCNUMBER", itoa(t.DiscNumber))
	set("DISCTOTAL", itoa(t.DiscTotal))
	set("TOTALDISCS", itoa(t.DiscTotal))

	f.Meta = withoutBlocks(f.Meta, flac.VorbisComment, flac.Picture)
	commentBlock := comment.Marshal()
	f.Meta = append(f.Meta, &commentBlock)

	if len(t.Cover) > 0 {
		// Artwork is an extra: a cover that does not decode, or is too large for a block, is
		// left out rather than failing the write.
		picture, err := flacpicture.NewFromImageData(flacpicture.PictureTypeFrontCover, "", t.Cover, t.coverMIME())
		if err == nil {
			if pictureBlock := picture.Marshal(); len(pictureBlock.Data) <= maxBlockLength {
				f.Meta = append(f.Meta, &pictureBlock)
			}
		}
	}
	return replaceFLAC(path, f)
}

// replaceFLAC saves f beside path and renames it into place, so path holds either the old
// file or the whole new one.
func replaceFLAC(path string, f *flac.File) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	temporary := path + ".tag"
	err = f.Save(temporary)
	if err == nil {
		err = os.Chmod(temporary, info.Mode().Perm())
	}
	if err == nil {
		err = os.Rename(temporary, path)
	}
	if err != nil {
		_ = os.Remove(temporary)
	}
	return err
}

// withoutBlocks drops every block of the given types, so a rewrite replaces them instead of
// accumulating duplicates.
func withoutBlocks(meta []*flac.MetaDataBlock, types ...flac.BlockType) []*flac.MetaDataBlock {
	drop := make(map[flac.BlockType]struct{}, len(types))
	for _, t := range types {
		drop[t] = struct{}{}
	}
	kept := meta[:0]
	for _, block := range meta {
		if _, skip := drop[block.Type]; !skip {
			kept = append(kept, block)
		}
	}
	return kept
}
