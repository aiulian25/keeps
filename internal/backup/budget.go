package backup

import (
	"fmt"

	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/secrets"
)

// Each read or write gets its own copy. Count logical tar entries and
// their unpadded contents, including the encoded manifest. Encryption and
// multipart overhead belong to the browser upload limit, not this format.
type archiveBudget struct {
	entriesLeft   int
	bytesLeft     int64
	manifestBytes int64
	blobBytes     int64
}

func newArchiveBudget() archiveBudget {
	return archiveBudget{
		entriesLeft:   config.BackupMaximumEntries,
		bytesLeft:     config.BackupMaximumTotalBytes,
		manifestBytes: 64 << 20,
		blobBytes:     config.AttachmentMaximumBytes,
	}
}

// consume runs before emitting a header or copying an incoming entry.
// Compare against remaining space so a large size cannot overflow a sum.
func (b *archiveBudget) consume(name string, size int64) error {
	if size < 0 {
		return ErrUnsafeEntry
	}
	if b.entriesLeft == 0 {
		return fmt.Errorf("%w: archive entry count exceeds the limit", ErrArchiveTooLarge)
	}
	switch name {
	case manifestPath:
		if size > b.manifestBytes {
			return fmt.Errorf("%w: manifest exceeds the %d byte limit", ErrArchiveTooLarge, b.manifestBytes)
		}
	case keyPath:
		if !secrets.ValidKeySize(size) {
			return ErrInvalidKey
		}
	case databasePath:
		// The database is bounded by the total, not the attachment limit.
	default:
		if size > b.blobBytes {
			return fmt.Errorf("%w: %s exceeds the %d byte file limit", ErrArchiveTooLarge, name, b.blobBytes)
		}
	}
	if size > b.bytesLeft {
		return fmt.Errorf("%w: archive exceeds the total size limit", ErrArchiveTooLarge)
	}
	b.entriesLeft--
	b.bytesLeft -= size
	return nil
}
