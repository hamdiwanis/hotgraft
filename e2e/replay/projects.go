//go:build unix

package main

import "time"

// project is a program whose history can be replayed.
type project struct {
	name     string
	repo     string
	commit   string            // the newest to save
	module   string            // the folder of its module, if it's not the root
	main     string            // the package of the server
	flags    string            // build flags, for GOFLAGS
	args     []string          // of the program; {port} and {data} are filled in
	env      []string          // the same
	prepare  map[string]string // files that a build needs and git doesn't have
	config   map[string]string // files in {data}
	requests []request         // the first says when the program is ready
	settle   time.Duration     // what it does by itself after a start takes this long
	tests    []string          // packages whose tests run
}

func get(paths ...string) []request {
	var r []request
	for _, p := range paths {
		r = append(r, request{path: p})
	}
	return r
}

func join(lists ...[]request) []request {
	var r []request
	for _, l := range lists {
		r = append(r, l...)
	}
	return r
}

// page stands in for a frontend that another tool builds.
const page = "<!doctype html><title>replay</title>"

var (
	jsonBody = []string{"Content-Type: application/json"}
	bearer   = []string{"Content-Type: application/json", "Authorization: Bearer {saved}"}
	token    = []string{"Content-Type: application/json", "Authorization: {saved}"}
	admin    = []string{"Content-Type: application/json", "Authorization: Basic YWRtaW46YWRtaW4="}
	client   = []string{"Content-Type: application/x-www-form-urlencoded", "Authorization: Basic YXBwOmFwcC1zZWNyZXQ="}
)

// with is get with a header.
func with(header []string, paths ...string) []request {
	r := get(paths...)
	for i := range r {
		r[i].header = header
	}
	return r
}

func each(list []string, f func(string) []request) []request {
	var r []request
	for _, x := range list {
		r = append(r, f(x)...)
	}
	return r
}

var projects = []project{
	{
		name:   "go-httpbin",
		repo:   "https://github.com/mccutchen/go-httpbin",
		commit: "cf303e742bde083e4ce0da3b4ec09febdbcd615f",
		main:   "./cmd/go-httpbin",
		args:   []string{"-host", "127.0.0.1", "-port", "{port}"},
		requests: join(
			get("/status/200", "/", "/get?a=1&b=2&b=3", "/headers", "/status/418", "/status/200:3,500:0", "/json", "/xml", "/html", "/encoding/utf8", "/robots.txt", "/deny",
				"/base64/aGVsbG8=", "/base64/encode/hello", "/bytes/16?seed=7", "/stream-bytes/16?seed=7&chunk_size=4", "/stream/3", "/range/40", "/links/4/1", "/cache/10", "/etag/abc",
				"/redirect/2", "/relative-redirect/2", "/absolute-redirect/2", "/redirect-to?url=/get", "/cookies/set?k=v", "/cookies/delete?k", "/response-headers?X-A=1", "/user-agent", "/ip", "/uuid",
				"/gzip", "/deflate", "/image/svg", "/forms/post", "/unstable?seed=3&failure_rate=0.5", "/delay/0", "/drip?numbytes=5&duration=0&delay=0", "/sse?count=2&duration=0&delay=0", "/env", "/hostname", "/nothing"),
			[]request{
				{method: "POST", path: "/post?x=1", body: "a=1&b=2", header: []string{"Content-Type: application/x-www-form-urlencoded"}},
				{method: "POST", path: "/anything/x", body: `{"a":[1,2,{"b":null}]}`, header: []string{"Content-Type: application/json"}},
				{method: "PUT", path: "/put", body: "text", header: []string{"Content-Type: text/plain"}},
				{method: "PATCH", path: "/patch", body: "text"},
				{method: "DELETE", path: "/delete"},
				{path: "/cookies", header: []string{"Cookie: k=v; l=w"}},
				{path: "/basic-auth/u/p", header: []string{"Authorization: Basic dTpw"}},
				{path: "/hidden-basic-auth/u/p"},
				{path: "/bearer", header: []string{"Authorization: Bearer t"}},
				{path: "/digest-auth/auth/u/p"},
				{path: "/image", header: []string{"Accept: image/webp"}},
				{path: "/etag/abc", header: []string{`If-None-Match: "abc"`}},
			}),
		tests: []string{"./httpbin", "./httpbin/digest"},
	},
	{
		name:    "memos",
		repo:    "https://github.com/usememos/memos",
		commit:  "2f20b8d2c69dcdf4d52ca38eeb8afeee3dda84a5",
		flags:   "-ldflags=-X=github.com/usememos/memos/internal/version.Version=27.01.0", // or it wants a commit
		main:    "./cmd/memos",
		args:    []string{"--addr", "127.0.0.1", "--port", "{port}", "--data", "{data}", "--rate-limit=false"},
		prepare: map[string]string{"server/frontend/dist/index.html": page, "server/router/frontend/dist/index.html": page},
		requests: join(
			get("/healthz", "/", "/api/instance/profile", "/api/v1/instance/profile"),
			each([]string{"/api", "/api/v1"}, func(api string) []request {
				return join([]request{
					{method: "POST", path: api + "/users", body: `{"username":"ann","password":"secret-123","role":"ADMIN"}`, header: jsonBody},
					{method: "POST", path: api + "/auth/signin", body: `{"passwordCredentials":{"username":"ann","password":"secret-123"}}`, header: jsonBody, save: `"accessToken":\s*"([^"]+)"`},
					{method: "POST", path: api + "/memos", body: `{"content":"# Title\n\n- [ ] a #tag\n- [x] b https://example.com ` + "`code`" + `","visibility":"PUBLIC"}`, header: bearer},
					{method: "POST", path: api + "/memos", body: `{"content":"private **bold** #tag/sub"}`, header: bearer},
				}, with(bearer, api+"/auth/me", api+"/users", api+"/users/ann", api+"/memos", api+"/memos?pageSize=1", `/api/memos?filter=tag%20in%20%5B%22tag%22%5D`, api+"/attachments", api+"/spaces",
					api+"/instance/stats", api+"/instance/settings/GENERAL", api+"/users/ann:getStats", api+"/users/ann/settings", api+"/users/ann/notifications", api+"/identity-providers"))
			}),
			get("/explore/rss.xml", "/u/ann/rss.xml", "/api/memos", "/sitemap.xml", "/robots.txt")),
		tests: []string{"./server/api", "./store", "./markdown", "./filter"},
	},
	{
		name:   "pocketbase",
		repo:   "https://github.com/pocketbase/pocketbase",
		commit: "7f2773ec234b62d0b80ca47c508397cb3d0da3ea",
		main:   "./examples/base",
		args:   []string{"--dir", "{data}/pb", "serve", "--http", "127.0.0.1:{port}"},
		requests: join(
			get("/api/health", "/api/settings", "/api/collections", "/api/collections/users/auth-methods"),
			[]request{
				{method: "POST", path: "/api/collections/users/records", body: `{"email":"ann@example.com","password":"secret-123","passwordConfirm":"secret-123","name":"Ann"}`, header: jsonBody},
				{method: "POST", path: "/api/collections/users/records", body: `{"email":"x","password":"1"}`, header: jsonBody},
				{method: "POST", path: "/api/collections/users/auth-with-password", body: `{"identity":"ann@example.com","password":"secret-123"}`, header: jsonBody, save: `"token":"([^"]+)"`},
				{method: "POST", path: "/api/collections/users/auth-refresh", header: token},
				{method: "POST", path: "/api/collections/users/request-password-reset", body: `{"email":"nobody@example.com"}`, header: jsonBody},
				{method: "POST", path: "/api/batch", body: `{"requests":[]}`, header: jsonBody},
			},
			with(token, "/api/collections/users/records", "/api/collections/users/records?filter=name~%22A%22&sort=-created&fields=name,email", "/api/collections/users/records?filter=(", "/api/collections/users/records/none", "/api/logs", "/api/backups", "/api/crons", "/api/nothing")),
		tests: []string{"./apis", "./core", "./tools/search", "./tools/types"},
	},
	{
		name:   "gatus",
		repo:   "https://github.com/TwiN/gatus",
		commit: "47924b4ffd222038def1117eef04cc27dca0f4cb",
		main:   ".",
		args:   []string{},
		env:    []string{"GATUS_CONFIG_PATH={data}/config.yaml"},
		config: map[string]string{"config.yaml": `
web: {address: 127.0.0.1, port: {port}}
metrics: true
storage: {type: memory}
ui: {title: Replay, description: d, header: h, custom-css: ".a{}"}
external-endpoints:
  - {name: ext, group: core, token: secret}
endpoints:
  - name: self
    group: core
    url: "http://127.0.0.1:{port}/health"
    interval: 1h
    conditions: ["[STATUS] == 200", "[BODY].status == UP", "[RESPONSE_TIME] < 5000"]
  - name: wrong
    url: "http://127.0.0.1:{port}/health"
    interval: 1h
    conditions: ["[STATUS] == 404", "len([BODY].status) == 9"]
`},
		requests: join(
			get("/health", "/", "/endpoints/core_self", "/css/custom.css", "/api/v1/config", "/api/v1/endpoints/statuses", "/api/v1/endpoints/core_self/statuses", "/api/v1/endpoints/_wrong/statuses", "/api/v1/endpoints/none/statuses",
				"/api/v1/endpoints/core_self/health/badge.svg", "/api/v1/endpoints/_wrong/health/badge.svg", "/api/v1/endpoints/core_self/health/badge.shields", "/api/v1/endpoints/core_self/uptimes/24h", "/api/v1/endpoints/core_self/uptimes/7d/badge.svg",
				"/api/v1/suites/statuses", "/api/v1/endpoints/core_self/response-times/9h", "/nothing"),
			[]request{
				{method: "POST", path: "/api/v1/endpoints/core_ext/external?success=perhaps&error=e&duration=2s", header: []string{"Authorization: Bearer secret"}},
				{method: "POST", path: "/api/v1/endpoints/core_ext/external?success=true", header: []string{"Authorization: Bearer wrong"}},
				{path: "/api/v1/endpoints/core_ext/statuses"},
			}),
		settle: 3 * time.Second, // it checks one endpoint after the other
		tests:  []string{"./config/endpoint", "./config", "./api", "./watchdog", "./client"},
	},
	{
		name:   "glance",
		repo:   "https://github.com/glanceapp/glance",
		commit: "46993f2a069f66086645fce925f08947f651b448",
		main:   ".",
		args:   []string{"--config", "{data}/glance.yml"},
		config: map[string]string{"glance.yml": `
server: {host: 127.0.0.1, port: {port}}
theme: {background-color: 50 1 6, primary-color: 24 97 58}
pages:
  - name: Home
    columns:
      - size: small
        widgets:
          - {type: clock, hour-format: 24h}
          - {type: calendar}
          - type: bookmarks
            groups: [{title: A, links: [{title: B, url: "https://example.com"}]}]
          - {type: to-do}
      - size: full
        widgets:
          - {type: html, source: "<b>x</b>"}
          - {type: search, search-engine: duckduckgo, bangs: [{title: YT, shortcut: "!yt", url: "https://example.com/?q={QUERY}"}]}
          - type: group
            widgets: [{type: html, source: a}, {type: html, source: b}]
          - {type: rss, feeds: [{url: "http://127.0.0.1:{port}/nothing.xml"}]}
          - {type: monitor, sites: [{title: self, url: "http://127.0.0.1:{port}/api/healthz"}]}
  - name: Second
    columns: [{size: full, widgets: [{type: iframe, source: "https://example.com"}]}]
`},
		requests: get("/api/healthz", "/", "/home", "/second", "/api/pages/home/content/", "/api/pages/second/content/", "/manifest.json", "/login", "/nothing", "/api/widgets/1/x"),
		tests:    []string{"./internal/glance"},
	},
	{
		name:   "ntfy",
		repo:   "https://github.com/binwiederhier/ntfy",
		commit: "613de34e8b3c769dcd817086da134d4b6f85d6d8",
		main:   ".",
		args: []string{"serve", "--base-url", "http://127.0.0.1:{port}", "--listen-http", "127.0.0.1:{port}", "--cache-file", "{data}/cache.db", "--auth-file", "{data}/auth.db", "--attachment-cache-dir", "{data}/files", "--enable-login", "--visitor-request-limit-burst", "100000", "--visitor-message-daily-limit", "100000",
			"--auth-users", "ann:$2a$10$v5eleALnlLOkgjMTQmSyNuU.MCt2d5/Dc1ilvLBfyL9naa719h4eu:user"}, // secret-123
		prepare: map[string]string{"server/site/index.html": page, "server/site/app.html": page, "server/docs/index.html": page},
		requests: join(
			get("/v1/health", "/", "/config.js", "/manifest.webmanifest", "/v1/config", "/v1/stats", "/v1/version"),
			[]request{
				{method: "POST", path: "/mytopic", body: "hello", header: []string{"Title: T", "Tags: a,warning", "Priority: 4", "Click: https://example.com", "Actions: view, Open, https://example.com"}},
				{method: "POST", path: "/", body: `{"topic":"mytopic","message":"**m**","markdown":true,"delay":"1h"}`},
				{method: "PUT", path: "/mytopic?tpl=1&m=x{{.a}}", body: `{"a":5}`},
				{method: "PUT", path: "/mytopic?f=a.txt", body: "a file"},
				{method: "POST", path: "/my%20topic", body: "x"},
			},
			with([]string{"Authorization: Basic YW5uOnNlY3JldC0xMjM="}, "/v1/account", "/mytopic/auth"),
			get("/mytopic/json?poll=1&since=all", "/mytopic/raw?poll=1&since=all", "/mytopic/sse?poll=1&since=all&priority=4", "/mytopic/json?poll=1&scheduled=1", "/v1/users", "/mytopic/publish?message=m", "/nothing/nothing")),
		tests: []string{"./user", "./cmd", "./template/sprig", "./topic"}, // those of ./server take two minutes
	},
	{
		name:   "nats-server",
		repo:   "https://github.com/nats-io/nats-server",
		commit: "164418744058e704ded16bd015c6804e6c06b5c0",
		main:   ".",
		args:   []string{"-a", "127.0.0.1", "-p", "-1", "-m", "{port}", "-js", "-sd", "{data}", "--server_name", "one"},
		requests: get("/healthz", "/", "/varz", "/connz?subs=detail", "/routez", "/gatewayz", "/leafz", "/subsz?subs=1", "/accountz", "/accountz?acc=$G", "/accstatz?unused=1", "/jsz?accounts=1&streams=1&config=1", "/healthz?js-enabled-only=true",
			"/ipqueuesz", "/raftz", "/nothing"),
	},
	{
		name:   "dex",
		repo:   "https://github.com/dexidp/dex",
		commit: "887905df054c2d1a69c24a6ef152e8266c3118b6",
		main:   "./cmd/dex",
		args:   []string{"serve", "{data}/config.yaml"},
		config: map[string]string{"config.yaml": `
issuer: http://127.0.0.1:{port}/dex
storage: {type: sqlite3, config: {file: "{data}/dex.db"}}
web: {http: "127.0.0.1:{port}"}
oauth2: {skipApprovalScreen: true, passwordConnector: local}
staticClients:
  - {id: app, redirectURIs: ["http://127.0.0.1:5555/callback"], name: App, secret: app-secret}
connectors:
  - {type: mockCallback, id: mock, name: Example}
enablePasswordDB: true
staticPasswords:
  - {email: admin@example.com, hash: "$2a$10$2b2cU8CPhOTaGrs1HRQuAueS7JTT5ZHsHSzYiFPm1leZck7Mc8T4W", username: admin, userID: 08a8684b-db88-4b73-90a9-3cd1661f5466}
`},
		requests: join(
			get("/dex/healthz", "/dex/.well-known/openid-configuration", "/dex/keys", "/dex", "/dex/auth?client_id=app&redirect_uri=http%3A%2F%2F127.0.0.1%3A5555%2Fcallback&response_type=code&scope=openid+email&state=s",
				"/dex/auth?client_id=none", "/dex/auth/local?client_id=app&redirect_uri=http%3A%2F%2F127.0.0.1%3A5555%2Fcallback&response_type=code&scope=openid&state=s", "/dex/userinfo", "/dex/device", "/dex/theme/styles.css", "/dex/nothing"),
			[]request{
				{method: "POST", path: "/dex/token", body: "grant_type=password&scope=openid+email+profile+offline_access&username=admin@example.com&password=password", header: client, save: `"access_token":"([^"]+)"`},
				{path: "/dex/userinfo", header: bearer},
				{method: "POST", path: "/dex/token/introspect", body: "token={saved}", header: client},
				{method: "POST", path: "/dex/token", body: "grant_type=client_credentials&scope=openid", header: client},
				{method: "POST", path: "/dex/token", body: "grant_type=authorization_code&code=none", header: client},
				{method: "POST", path: "/dex/token", body: "grant_type=password&username=admin@example.com&password=wrong", header: client},
				{method: "POST", path: "/dex/device/code", body: "client_id=app&scope=openid", header: client},
			}),
		tests: []string{"./server", "./cmd/dex", "./server/signer", "./storage/sql", "./connector/oidc"},
	},
	{
		name:   "soft-serve",
		repo:   "https://github.com/charmbracelet/soft-serve",
		commit: "e87b6c01725c8f5fc3632dfc7e01c1d3f4573840",
		main:   "./cmd/soft",
		args:   []string{"serve"},
		env: []string{"SOFT_SERVE_DATA_PATH={data}", "SOFT_SERVE_HTTP_LISTEN_ADDR=127.0.0.1:{port}", "SOFT_SERVE_SSH_LISTEN_ADDR=127.0.0.1:0", "SOFT_SERVE_GIT_LISTEN_ADDR=127.0.0.1:0", "SOFT_SERVE_STATS_LISTEN_ADDR=127.0.0.1:0",
			"SOFT_SERVE_HTTP_PUBLIC_URL=http://127.0.0.1:{port}", "SOFT_SERVE_DEFAULT_REPO=.soft-serve"},
		requests: get("/livez", "/readyz", "/.soft-serve?go-get=1", "/.soft-serve", "/.soft-serve.git/info/refs?service=git-upload-pack", "/.soft-serve.git/info/refs?service=git-receive-pack", "/.soft-serve.git/HEAD", "/none.git/info/refs?service=git-upload-pack", "/nothing"),
		tests:    []string{"./pkg/backend", "./pkg/web", "./pkg/ssh/cmd", "./pkg/config", "./git"},
	},
	{
		name:    "gotify",
		repo:    "https://github.com/gotify/server",
		commit:  "7a747e80e8a82144920aa732bd947f799b39b17f",
		main:    ".",
		args:    []string{},
		env:     []string{"GOTIFY_SERVER_LISTENADDR=127.0.0.1", "GOTIFY_SERVER_PORT={port}", "GOTIFY_DATABASE_CONNECTION={data}/gotify.db", "GOTIFY_UPLOADEDIMAGESDIR={data}/images", "GOTIFY_PLUGINSDIR={data}/plugins"},
		prepare: map[string]string{"ui/build/index.html": page, "ui/build/manifest.json": "{}"},
		requests: join(
			get("/health", "/", "/version", "/gotifyinfo", "/docs", "/swagger", "/message"),
			[]request{
				{method: "POST", path: "/client", body: `{"name":"c"}`, header: admin},
				{method: "POST", path: "/application", body: `{"name":"app","description":"d","defaultPriority":3}`, header: admin, save: `"token":"([^"]+)"`},
				{method: "POST", path: "/message", body: `{"message":"m","title":"t","extras":{"client::display":{"contentType":"text/markdown"}}}`, header: []string{"Content-Type: application/json", "X-Gotify-Key: {saved}"}},
				{method: "POST", path: "/message", body: `{"title":"t"}`, header: []string{"Content-Type: application/json", "X-Gotify-Key: {saved}"}},
				{method: "POST", path: "/user", body: `{"name":"bob","pass":"bob-secret","admin":false}`, header: admin},
			},
			with(admin, "/application", "/client", "/message", "/message?limit=1", "/message?limit=x", "/current/user", "/user", "/user/1", "/plugin", "/application/1/message", "/nothing")),
		tests: []string{"./api", "./database", "./auth", "./router", "./config", "./api/stream"},
	},
	{
		name:   "caddy",
		repo:   "https://github.com/caddyserver/caddy",
		commit: "90f8d614a0436666bc3ceed5c3a4c46a2fffc295",
		main:   "./cmd/caddy",
		args:   []string{"run", "--config", "{data}/Caddyfile"},
		env:    []string{"XDG_DATA_HOME={data}", "XDG_CONFIG_HOME={data}"},
		config: map[string]string{"a.txt": "a file\n", "b.html": "<h1>{{.Req.Method}} {{placeholder \"http.request.uri.path\"}}</h1>", "Caddyfile": `
{
	admin off
	auto_https off
}
http://127.0.0.1:{port} {
	bind 127.0.0.1
	encode gzip
	log {
		output file {data}/log
	}
	route /files/* {
		uri strip_prefix /files
		templates
		file_server browse {
			root {data}
			hide *.db log caddy
		}
	}
	handle /proxy/* {
		reverse_proxy 127.0.0.1:{port} {
			rewrite /say{uri}
			header_up X-A b
		}
	}
	basic_auth /private {
		ann $2a$14$Zkx19XLiW6VYouLHR5NmfOFU0z2GTNmpkT/5qqR7hx4IjWJPDhjvG
	}
	rewrite /old /say/new
	redir /go /say permanent
	header /say* X-Said yes
	@q query a=1
	respond @q "q {query}" 201
	handle_errors {
		respond "{err.status_code} {err.status_text}"
	}
	respond /say* "said {method} {path} {header.X-A}"
}
`},
		requests: join(
			get("/say", "/say/x", "/old", "/go", "/say?a=1", "/files/a.txt", "/files/b.html", "/files/none", "/proxy/x", "/private", "/nothing"),
			[]request{
				{path: "/files/", header: []string{"Accept: application/json"}},
				{path: "/files/a.txt", header: []string{"Range: bytes=2-4"}},
				{method: "POST", path: "/say", body: "x"},
			}),
		tests: []string{"./modules/caddyhttp", "./modules/caddyhttp/reverseproxy", "./caddyconfig/httpcaddyfile", "./modules/caddytls", "./modules/caddyhttp/fileserver"},
	},
	{
		name:   "opengist",
		repo:   "https://github.com/thomiceli/opengist",
		commit: "cb9e9d93e155e6a47be96ab48fff5ac39e566dcc",
		main:   ".",
		flags:  "-tags=fs_embed",
		args:   []string{},
		env:    []string{"OG_OPENGIST_HOME={data}", "OG_HTTP_HOST=127.0.0.1", "OG_HTTP_PORT={port}", "OG_SSH_GIT_ENABLED=false", "OG_API_ENABLED=true", "OG_SECRET_KEY=secret"},
		prepare: map[string]string{"public/.vite/manifest.json": "{}", "public/manifest.json": "{}", "public/assets/a.js": "", "public/assets/a.css": "", "public/assets/a.svg": "", "public/assets/a.png": "", "public/assets/a.ttf": "", "public/assets/a.woff": "", "public/assets/a.woff2": "",
			"public/assets/a.ico": "", "public/assets/jupyter/a.js": ""},
		requests: get("/healthcheck", "/", "/all", "/-/login", "/-/register", "/search?q=x", "/all?sort=updated&order=asc", "/api/v1/gists", "/api/v1/openapi.yaml", "/api/v1/user", "/ann", "/ann/none", "/nothing/x/y", "/metrics"),
		tests:    []string{"./internal/db", "./internal/web/server", "./internal/git", "./internal/render"}, // those of ./internal/web/handlers take minutes
	},
}
