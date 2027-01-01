package diff

import "strings"

// Functions of the standard library that only make a value from what they are
// given, and leave nothing behind: no goroutine, no open file, nothing
// registered. What is not here counts as if it did.

// anything is for the packages of which all functions are like that.
var anything = []string{"*"}

// builders are those functions, by package. A package that is here for some
// functions only has none of the others.
var builders = map[string][]string{
	"cmp":             anything,
	"crypto/elliptic": {"P224", "P256", "P384", "P521"},
	"crypto/md5":      {"Sum"},
	"crypto/mldsa":    {"MLDSA44", "MLDSA65", "MLDSA87"},
	"crypto/sha1":     {"Sum"},
	"crypto/sha256":   {"Sum*"},
	"crypto/sha512":   {"Sum*"},
	"encoding/base32": {"NewEncoding", "Encoding.*", "(*Encoding).*"},
	"encoding/base64": {"NewEncoding", "Encoding.*", "(*Encoding).*"},
	"encoding/binary": anything,
	"encoding/hex":    {"DecodeString", "EncodeToString", "Decode", "Encode"},
	"encoding/pem":    {"Decode", "EncodeToMemory"},
	"html":            anything,
	"html/template":   {"Must", "New", "(*Template).New", "(*Template).Parse", "(*Template).Funcs", "(*Template).Delims", "(*Template).Option", "(*Template).Lookup", "(*Template).Name", "(*Template).Clone", "HTMLEscape*", "JSEscape*", "URLQueryEscaper"},
	"maps":            anything,
	"math":            anything,
	"math/big":        anything,
	"math/bits":       anything,
	"math/cmplx":      anything,
	"mime":            {"FormatMediaType", "ParseMediaType"},
	"net":             {"ParseIP", "ParseCIDR", "ParseMAC", "IPv4", "IPv4Mask", "CIDRMask", "JoinHostPort", "SplitHostPort", "IP.*", "IPMask.*", "(*IPNet).*"},
	"net/http":        {"StatusText", "CanonicalHeaderKey", "DetectContentType"},
	"net/netip":       anything,
	"net/url":         anything,
	"os":              {"Getenv", "LookupEnv"},
	"path":            anything,
	"path/filepath":   {"Abs", "Base", "Clean", "Dir", "Ext", "FromSlash", "IsAbs", "IsLocal", "Join", "Match", "Rel", "Split", "SplitList", "ToSlash", "VolumeName"},
	"reflect":         {"TypeOf"},
	"regexp":          anything,
	"regexp/syntax":   anything,
	"text/template":   {"Must", "New", "(*Template).New", "(*Template).Parse", "(*Template).Funcs", "(*Template).Delims", "(*Template).Option", "(*Template).Lookup", "(*Template).Name", "(*Template).Clone"},
	"time":            {"Date", "FixedZone", "LoadLocation", "Parse*", "Unix*", "Duration.*", "(*Location).String", "Month.String", "Weekday.String", "Time.*"},
	"unicode":         anything,
	"unicode/utf16":   anything,
	"unicode/utf8":    anything,

	"internal/bytealg":     anything,
	"internal/godebug":     {"New"},
	"internal/stringslite": anything,
	"slices":               anything,
	"strconv":              anything,
}

// callers are builders that call what they are given.
var callers = map[string]callees{
	"bytes":         {any: true},
	"encoding/json": {methods: []string{"MarshalJSON", "MarshalText", "UnmarshalJSON", "UnmarshalText", "IsZero", "MarshalJSONTo", "UnmarshalJSONFrom"}},
	"errors":        {methods: []string{"Is", "As", "Unwrap", "Error"}},
	"fmt":           {methods: []string{"String", "Error", "Format", "GoString"}},
	"sort":          {any: true},
	"strings":       {any: true},
}

// of callers, those that are builders.
var callerFuncs = map[string][]string{
	"bytes":         anything,
	"encoding/json": {"Marshal", "MarshalIndent", "Unmarshal", "Valid"},
	"errors":        anything,
	"fmt":           {"Sprint*", "Errorf", "Append*"},
	"sort":          anything,
	"strings":       anything,
}

// quiet are builders that call nothing, in packages of which others do.
var quiet = map[string][]string{
	"maps":       {"clone"},
	"bytes":      {"Buffer.*", "(*Buffer).String", "(*Buffer).Bytes", "(*Buffer).Write*", "New*", "Contains", "Equal", "Join", "Repeat", "Replace*", "Split*", "ToLower", "ToUpper", "Trim", "TrimSpace", "TrimPrefix", "TrimSuffix"},
	"errors":     {"New"},
	"crypto/tls": {"CipherSuite*", "CipherSuites", "InsecureCipherSuites", "ClientAuthType.String", "CurveID.String", "SignatureScheme.String", "VersionName", "X509KeyPair"},
	"log/slog":   {"Any", "Bool", "Duration", "Float64", "Int", "Int64", "Level.*", "String", "Time", "Uint64"},
	"strings":    {"(*Builder).*", "(*Replacer).*", "Clone", "Compare", "Contains", "ContainsAny", "ContainsRune", "Count", "Cut", "CutPrefix", "CutSuffix", "EqualFold", "Fields", "HasPrefix", "HasSuffix", "Index", "IndexAny", "IndexByte", "IndexRune", "Join", "LastIndex", "LastIndexByte", "New*", "Repeat", "Replace", "ReplaceAll", "Split", "SplitAfter", "SplitAfterN", "SplitN", "Title", "ToLower", "ToTitle", "ToUpper", "ToValidUTF8", "Trim", "TrimLeft", "TrimPrefix", "TrimRight", "TrimSpace", "TrimSuffix"},
}

// builds reports whether the function with the symbol name is a builder, and
// what it calls.
func builds(name string) (ok bool, calls callees) {
	pkg, f := symbolPackage(name)
	switch {
	case matches(quiet[pkg], f):
		return true, callees{}
	case matches(callerFuncs[pkg], f):
		return true, callers[pkg]
	case !matches(builders[pkg], f):
		return false, callees{}
	}
	// By the names that the standard library gives to functions that are
	// called with a function or an io.RuneReader.
	any := strings.Contains(f, "Func") && !strings.Contains(f, "Template).Funcs") || strings.Contains(f, "Reader") || pkg == "maps" || pkg == "slices" || pkg == "encoding/binary"
	return true, callees{any: any}
}
