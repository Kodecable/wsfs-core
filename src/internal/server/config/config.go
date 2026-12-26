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
	CustomResources string
}

type Webdav struct {
	Enable                 bool
	AllowPropfindInfDepth  bool
	EnableContentTypeProbe bool
	Webui                  Webui
}

type WSFS struct {
	Enable                    bool
	InsecureSessionIdMathRand bool
	EnableLink                bool
	AllowedXAttrPrefix        []string
	MaxSessions               int
	DefaultUserMaxSessions    int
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
	ServerHeader string
	FsIds        util.OptionalFsIds
}

type User struct {
	Name        string
	SecretHash  string
	ReadOnly    bool
	Storage     string
	MaxSessions *int
}

type AnonymousUser struct {
	Enable      bool
	ReadOnly    bool
	Storage     string
	MaxSessions *int
}

type Storage struct {
	Id       string
	Path     string
	ReadOnly bool
}
