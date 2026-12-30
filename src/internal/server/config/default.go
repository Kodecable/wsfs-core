package config

var Default = Server{
	filePath: "",
	Listener: Listener{
		Address: ":20001",
		Network: "tcp",
		TLS: TLS{
			Enable:   false,
			CertFile: "/srv/ssl/cert",
			KeyFile:  "/srv/ssl/key",
		},
	},
	Webdav: Webdav{
		Enable:                     true,
		ContentTypeProbe:           nil,
		EmitETagWeakPrefix:         false,
		AllowPropfindInfDepth:      false,
		DisableRecursiveOperations: false,
		Webui: Webui{
			Enable:       true,
			ShowDirSize:  false,
			HideDirSlash: false,
		},
	},
	WSFS: WSFS{
		Enable:                    true,
		InsecureSessionIdMathRand: false,
	},
	ProxyAuth: ProxyAuth{
		Enable:             false,
		PercentEncodedPath: false,
	},
	Anonymous: AnonymousUser{
		Enable:   false,
		ReadOnly: true,
	},
	Users:    []User{},
	Storages: []Storage{},
	NoIndex:  true,
}
