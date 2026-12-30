## WebDAV `If` on OPTIONS

RFC 9110 §13.2.1 covers HTTP conditional fields. WSFS also ignores WebDAV `If` on OPTIONS for compatibility with most implementations in this comparison.

| Implementation | Version / commit | Source | Evaluates `If` |
|---|---|---|---|
| Apache mod_dav | `2.4.65` | [modules/dav/main/mod_dav.c:1699](https://github.com/apache/httpd/blob/2.4.65/modules/dav/main/mod_dav.c#L1699) | No |
| SabreDAV | `4.7.0` | [lib/DAV/Server.php:466](https://github.com/sabre-io/dav/blob/4.7.0/lib/DAV/Server.php#L466) | Yes |
| Rust dav-server | `0.12.1` | [src/handle_options.rs:9](https://docs.rs/dav-server/0.12.1/src/dav_server/handle_options.rs.html#9) | No |
| Rust webdav-handler | `0.2.0` | [src/handle_options.rs:9](https://docs.rs/webdav-handler/0.2.0/src/webdav_handler/handle_options.rs.html#9) | No |
| Dufs | `ded887693dc4` | [src/server/mod.rs:625](https://github.com/sigoden/dufs/blob/ded887693dc468512b1dfbb3294960df11a5835c/src/server/mod.rs#L625) | No |
| Go x/net/webdav | `40a0a189809a` | [webdav/webdav.go:172](https://github.com/golang/net/blob/40a0a189809a998e2e62a8279990087f94fd01f6/webdav/webdav.go#L172) | No |
| Apache Tomcat | `11.0.10` | [java/org/apache/catalina/servlets/WebdavServlet.java:791](https://github.com/apache/tomcat/blob/11.0.10/java/org/apache/catalina/servlets/WebdavServlet.java#L791) | No |
| WsgiDAV | `4.4.0` | [wsgidav/request_server.py:1476](https://github.com/mar10/wsgidav/blob/v4.4.0/wsgidav/request_server.py#L1476) | No |

## Credit

Some files in this directory are partially refactored from golang.org/x/net/webdav
Original copyright: Copyright 2014 The Go Authors. All rights reserved.
Original license: BSD-3-Clause
