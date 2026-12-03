//go:build unix

package unix

import (
	"os"
	"testing"

	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/hanwen/go-fuse/v3/fuse"
)

func TestAttrFromFileInfo(t *testing.T) {
	ids := util.FsIds{Uid: 1, Gid: 2, OtherUid: 3, OtherGid: 4}
	fi := wsfsprotocol.FileInfo{
		Size:    4096,
		Mode:    uint32(os.ModeDir | 0o755),
		Flags:   wsfsprotocol.OWNER_UG | wsfsprotocol.TIME_ATIME | wsfsprotocol.TIME_CTIME | wsfsprotocol.TIME_BTIME,
		NLink:   3,
		InoHash: 0x1122334455667788,
		MTime:   wsfsprotocol.Timespec{Seconds: 100, Nanoseconds: 1},
		ATime:   wsfsprotocol.Timespec{Seconds: 200, Nanoseconds: 2},
		CTime:   wsfsprotocol.Timespec{Seconds: 300, Nanoseconds: 3},
		BTime:   wsfsprotocol.Timespec{Seconds: 400, Nanoseconds: 4},
	}

	var attr fuse.Attr
	attrFromFileInfo("/dir", &attr, &fi, &ids)

	if attr.Ino != fi.InoHash {
		t.Fatalf("ino = %#x, want %#x", attr.Ino, fi.InoHash)
	}
	if attr.Nlink != 3 {
		t.Fatalf("nlink = %d, want 3", attr.Nlink)
	}
	if attr.Atime != 200 || attr.Atimensec != 2 || attr.Ctime != 300 || attr.Ctimensec != 3 || attr.Mtime != 100 || attr.Mtimensec != 1 {
		t.Fatalf("timestamps = %d.%d/%d.%d/%d.%d, want 200.2/300.3/100.1",
			attr.Atime, attr.Atimensec, attr.Ctime, attr.Ctimensec, attr.Mtime, attr.Mtimensec)
	}
	if attr.Uid != 1 || attr.Gid != 2 {
		t.Fatalf("owner = %d:%d, want 1:2", attr.Uid, attr.Gid)
	}
	if attr.Mode&fuse.S_IFDIR == 0 {
		t.Fatalf("mode = %#o, want a directory", attr.Mode)
	}

	id := idFromStat(&attr, &fi)
	if id.Ino != fi.InoHash || id.Gen == 0 {
		t.Fatalf("stable attr = %+v, want ino %#x and a non-zero generation", id, fi.InoHash)
	}
}

func TestAttrFromFileInfoWithoutOptionalTimes(t *testing.T) {
	ids := util.FsIds{}
	fi := wsfsprotocol.FileInfo{
		Size:  1,
		Mode:  uint32(0o644),
		MTime: wsfsprotocol.Timespec{Seconds: 42, Nanoseconds: 7},
	}

	var attr fuse.Attr
	attrFromFileInfo("/file", &attr, &fi, &ids)

	if attr.Atime != 42 || attr.Ctime != 42 {
		t.Fatalf("atime/ctime = %d/%d, want the mtime fallback 42/42", attr.Atime, attr.Ctime)
	}
	if attr.Nlink != 0 {
		t.Fatalf("nlink = %d, want the reported 0", attr.Nlink)
	}
	if attr.Ino == 0 {
		t.Fatal("ino fell back to zero without a server identity")
	}
	if id := idFromStat(&attr, &fi); id.Gen != 1 {
		t.Fatalf("generation = %d, want the default 1", id.Gen)
	}
}

func TestOwnerFlags(t *testing.T) {
	ids := util.FsIds{Uid: 1, Gid: 2, OtherUid: 3, OtherGid: 4}

	cases := []struct {
		name    string
		setUID  bool
		uid     uint32
		setGID  bool
		gid     uint32
		origUid uint32
		origGid uint32
		allow   bool
		want    wsfsprotocol.FileInfoFlags
	}{
		{"no owner change keeps the relation", false, 0, false, 0, 1, 2, false, wsfsprotocol.OWNER_UG},
		{"own ids stay", true, 1, true, 2, 3, 4, false, wsfsprotocol.OWNER_UG},
		{"foreign user denied keeps the session user", true, 3, false, 0, 3, 4, false, wsfsprotocol.OWNER_UN},
		{"foreign user allowed becomes other", true, 3, false, 0, 3, 4, true, wsfsprotocol.OWNER_NN},
		{"foreign group denied keeps the session group", false, 0, true, 4, 3, 4, false, wsfsprotocol.OWNER_NG},
		{"foreign group allowed becomes other", false, 0, true, 4, 3, 4, true, wsfsprotocol.OWNER_NN},
		{"denied chown keeps the untouched group", true, 3, false, 0, 3, 2, false, wsfsprotocol.OWNER_UG},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ownerFlags(tc.setUID, tc.uid, tc.setGID, tc.gid,
				tc.origUid, tc.origGid, ids, tc.allow)
			if got != tc.want {
				t.Fatalf("flags = %d, want %d", got, tc.want)
			}
		})
	}
}
