package config

import "wsfs-core/internal/util"

type TLS struct {
	Enable   bool
	CertFile string
	KeyFile  string
}

type Webui struct {
	Enable          bool
	ShowDirSize     bool
	HideDirSlash    bool
	CustomResources string
}

type ContentTypeProbe string

const (
	ContentTypeProbeDisable ContentTypeProbe = "disable"
	ContentTypeProbeSafe    ContentTypeProbe = "safe"
	ContentTypeProbeAll     ContentTypeProbe = "all"
)

type Webdav struct {
	Enable                     bool
	AllowPropfindInfDepth      bool
	DisableRecursiveOperations bool
	ContentTypeProbe           *ContentTypeProbe
	EmitETagWeakPrefix         bool
	Webui                      Webui

	// Deprecated: use ContentTypeProbe. An explicit value takes precedence.
	EnableContentTypeProbe *bool
}

type WSFS struct {
	Enable                    bool
	InsecureSessionIdMathRand bool
	EnableLink                bool
	AllowedXAttrPrefix        []string
	MaxSessions               uint32
	DefaultUserMaxSessions    uint32
	LockWaitLimit             uint32
	LockSlowThresholdMs       uint32
	LockSlowIntervalMs        uint32
}

type Listener struct {
	Address string
	Network string
	TLS     TLS
}

type ProxyAuth struct {
	Enable             bool
	PercentEncodedPath bool
}

type Server struct {
	filePath     string // internal, path to this config file
	Listener     Listener
	Webdav       Webdav
	WSFS         WSFS
	ProxyAuth    ProxyAuth
	Storages     []Storage
	Anonymous    AnonymousUser
	Users        []User
	RealIpHeader string
	ServerHeader *string
	NoIndex      bool
	FsIds        util.OptionalFsIds
}

type User struct {
	Name        string
	SecretHash  string
	ReadOnly    bool
	Storage     string
	MaxSessions *uint32
}

type AnonymousUser struct {
	Enable      bool
	ReadOnly    bool
	Storage     string
	MaxSessions *uint32
}

type Storage struct {
	Id       string
	Path     string
	ReadOnly bool
}
