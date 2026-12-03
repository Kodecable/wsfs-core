//go:build windows || unix

package mount

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"wsfs-core/internal/client"
	cmdexit "wsfs-core/internal/cmd/exit"
	cmdflags "wsfs-core/internal/cmd/flags"
	cmdpassword "wsfs-core/internal/cmd/password"
	"wsfs-core/internal/util"
	"wsfs-core/internal/util/debugpprof"
	"wsfs-core/version"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

var (
	volumeLabel        string
	masqueradeAsNtfs   bool
	structTimeout      int16
	pingInterval       int16
	directMount        bool
	noLogTime          bool
	noLogColor         bool
	jsonLog            bool
	uid                uint32
	gid                uint32
	otherUid           uint32
	otherGid           uint32
	allowOtherOwner    bool
	logLevel           zerolog.Level = zerolog.InfoLevel
	certHash           string
	passwordSource     string
	xattrPrefixes      []string
	disableXAttrAppend bool
	noCache            bool
	debugPprofAddress  string
)

var MountCmd = &cobra.Command{
	Use:   "mount EndPoint MountPoint",
	Short: "Mount a Websocket Filesystem",
	Example: `  wsfs mount wsfs://username:password@localhost:20001/ /path/to/mountpoint
  wsfs mount wsfss+unix://host.name/path/to/socket.sock/./server/path/?wsfs /path/to/mountpoint
  wsfs mount windows.mountpoint.like "P:"`,
	Args: cobra.ExactArgs(2),
	RunE: func(c *cobra.Command, args []string) error {
		if pingInterval != 0 && pingInterval < 10 {
			return cmdexit.New(2, errors.New("bad ping interval: must be 0 or at least 10 seconds"))
		}
		if noCache {
			structTimeout = 0
		}

		fsIds, err := resolveFsIds(c)
		if err != nil {
			return cmdexit.New(1, err)
		}
		util.SetupZerolog(noLogTime, noLogColor, jsonLog, logLevel)
		if version.IsDebug() && c.Flags().Changed("debug-pprof") {
			pprofListener, err := debugpprof.Start(debugPprofAddress)
			if err != nil {
				return cmdexit.New(2, fmt.Errorf("start debug pprof: %w", err))
			}
			defer func() {
				if err := pprofListener.Close(); err != nil {
					log.Warn().Err(err).Msg("Stop debug pprof failed")
				}
			}()
			log.Info().Str("Addr", pprofListener.Address()).Msg("Debug pprof listening")
		}

		urlArg := args[0]
		if ok, _ := regexp.MatchString(`.*:?\/\/`, urlArg); !ok {
			urlArg = "//" + urlArg
		}

		inputedEndpoint, err := url.Parse(urlArg)
		if err != nil {
			return cmdexit.New(1, fmt.Errorf("parse endpoint URL failed: %w", err))
		}

		endpoint := url.URL{
			Host:        inputedEndpoint.Host,
			Path:        inputedEndpoint.Path,
			RawPath:     inputedEndpoint.RawPath,
			RawQuery:    inputedEndpoint.RawQuery,
			Fragment:    inputedEndpoint.RawFragment,
			RawFragment: inputedEndpoint.RawFragment,
		}
		username := inputedEndpoint.User.Username()
		passwd, hasURLPassword := inputedEndpoint.User.Password()
		passwd, err = cmdpassword.Resolve(passwd, hasURLPassword, username != "", passwordSource, c.Flags().Changed("password"))
		if err != nil {
			return cmdexit.New(1, err)
		}
		if username != "" && passwd == "" {
			fmt.Fprintln(os.Stderr, "Warning: password is empty")
		}
		switch strings.ToLower(inputedEndpoint.Scheme) {
		case "wsfs", "http", "":
			endpoint.Scheme = "ws"
		case "wsfss", "https":
			endpoint.Scheme = "wss"
		case "unix":
			endpoint.Scheme = "wsfs+unix"
		case "ws", "wss", "wsfs+unix", "wsfss+unix":
			endpoint.Scheme = inputedEndpoint.Scheme
		default:
			return cmdexit.New(1, fmt.Errorf("bad endpoint URL: unknown scheme; want 'wsfs' or 'wsfss', have: %s", inputedEndpoint.Scheme))
		}

		opts := client.MountOption{
			AttrTimeout:        time.Duration(structTimeout) * time.Second,
			EntryTimeout:       time.Duration(structTimeout) * time.Second,
			NegativeTimeout:    time.Duration(structTimeout) * time.Second,
			PingInterval:       time.Duration(pingInterval) * time.Second,
			UseFusemount:       !directMount,
			VolumeLabel:        volumeLabel,
			MasqueradeAsNtfs:   masqueradeAsNtfs,
			EnableFuseLog:      false,
			FuseFsName:         inputedEndpoint.Host,
			FsIds:              fsIds,
			AllowedXAttrPrefix: xattrPrefixes,
			DisableXAttrAppend: disableXAttrAppend,
			AllowOtherOwner:    allowOtherOwner,
			NoCache:            noCache,
		}
		if logLevel == zerolog.TraceLevel {
			opts.EnableFuseLog = true
		}

		err = client.Mount(args[1], endpoint.String(), certHash, username, passwd, opts)

		if err != nil {
			return cmdexit.New(2, fmt.Errorf("mount failed: %w", err))
		}
		return nil
	},
}

func resolveFsIds(c *cobra.Command) (util.FsIds, error) {
	ids := util.OptionalFsIds{}
	if c.Flags().Changed("uid") {
		ids.Uid = &uid
	}
	if c.Flags().Changed("gid") {
		ids.Gid = &gid
	}
	if c.Flags().Changed("other-uid") {
		ids.OtherUid = &otherUid
	}
	if c.Flags().Changed("other-gid") {
		ids.OtherGid = &otherGid
	}

	return ids.Resolve()
}

func init() {
	if version.IsDebug() {
		logLevel = zerolog.DebugLevel // default debug level in debug mode
		cmdflags.AddDebugPprofFlag(MountCmd.Flags(), &debugPprofAddress)
	}

	cmdflags.AddFsIDFlags(MountCmd.Flags(), &uid, &gid, &otherUid, &otherGid)
	MountCmd.Flags().BoolVar(&allowOtherOwner, "allow-other-owner", false, "Allow chown to a user or group other than the session's own; when disabled, the fields a chown changes keep the session's id (Unix only)")
	MountCmd.Flags().StringVar(&volumeLabel, "volume-label", "WSFS Storage", "Volume label (Windows only)")
	MountCmd.Flags().BoolVar(&directMount, "direct-mount", false, "Use mount syscall instead fusemount, root needed (Unix only)")
	MountCmd.Flags().Int16Var(&structTimeout, "struct-timeout", 60, "Fuse struct cache timeout in seconds, improves performance and inconsistency")
	MountCmd.Flags().Int16Var(&pingInterval, "ping-interval", 60, "WebSocket ping interval in seconds; 0 disables client keepalive")
	MountCmd.Flags().BoolVar(&masqueradeAsNtfs, "masquerade-as-ntfs", false, "Allow Windows to run executable as administrator (Windows only)")
	cmdflags.AddLoggingFlags(MountCmd.Flags(), &logLevel, &noLogTime, &noLogColor, &jsonLog)
	MountCmd.Flags().StringVar(&certHash, "cert-hash", "", "Only verify TLS server cert hash; copy the hash from the connection log")
	cmdflags.AddPasswordFlag(MountCmd.Flags(), &passwordSource)
	MountCmd.Flags().StringArrayVar(&xattrPrefixes, "xattr-prefix", nil, "Allow xattr names with this prefix; may be repeated")
	MountCmd.Flags().BoolVar(&disableXAttrAppend, "disable-xattr-append", false, "Return ERANGE instead of splitting oversized xattr writes")
	MountCmd.Flags().BoolVar(&noCache, "no-cache", false, "Disable caching; conflicts with --struct-timeout and bypasses the page cache for file data (Linux only)")
	// Caching is either bounded by a timeout or off entirely; combining the two
	// options leaves the intent ambiguous and used to be silently resolved in
	// favour of --no-cache.
	MountCmd.MarkFlagsMutuallyExclusive("no-cache", "struct-timeout")
	// BSD flock is always forwarded to the server now. The option is kept so
	// that existing scripts keep working; its value is ignored.
	MountCmd.Flags().String("flock", "", "Deprecated: BSD flock is always forwarded to the server, this option is ignored")
	_ = MountCmd.Flags().MarkDeprecated("flock", "BSD flock is always forwarded to the server")
}
