package timeval

import "wsfs-core/internal/share/wsfsprotocol"

// Times carries the timestamps of one filesystem object as reported by the
// backend. Flags says which of the optional timestamps are meaningful; MTime
// is always meaningful.
type Times struct {
	MTime wsfsprotocol.Timespec
	ATime wsfsprotocol.Timespec
	CTime wsfsprotocol.Timespec
	BTime wsfsprotocol.Timespec
	Flags wsfsprotocol.FileInfoFlags
}
