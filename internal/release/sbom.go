package main

import (
	"encoding/json"
	"runtime/debug"
	"strings"
	"time"
)

// component is something in hgo that another project made.
type component struct {
	name, version, licence, copyright string
	purl                              string // https://github.com/package-url/purl-spec
	comment                           string
	folder                            string // of the copy in this repository
}

// copied is the code of others in this repository (see NOTICE). The go
// command doesn't know where it came from. TestCopied fails if a folder with
// a licence of its own is missing here.
var copied = []component{
	{
		name: "github.com/pkujhd/goloader", version: "2695cfc5350631cc3becc1409162b12a885471b5",
		licence: "Apache-2.0", copyright: "Copyright 2019-2026 pkujhd",
		purl:    "pkg:github/pkujhd/goloader@2695cfc5350631cc3becc1409162b12a885471b5",
		comment: "A modified copy; internal/goloader/HOTGRAFT.md lists the changes.",
		folder:  "internal/goloader",
	},
	{
		name: "Go toolchain (cmd/internal)", version: "1.27.5",
		licence: "BSD-3-Clause", copyright: "Copyright 2009 The Go Authors",
		purl:    "pkg:github/golang/go@go1.27.5",
		comment: "Files generated from its sources, with tables from 1.25 and 1.26 too; see internal/goloader/toolchain/README.md.",
		folder:  "internal/goloader/toolchain",
	},
	{
		name: "golang.org/x/arch", version: "v0.18.1-0.20250605182141-b2f4e2807dec",
		licence: "BSD-3-Clause", copyright: "Copyright 2014 The Go Authors",
		purl:    "pkg:golang/golang.org/x/arch@v0.18.1-0.20250605182141-b2f4e2807dec#x86/x86asm",
		comment: "decode.go, inst.go and tables.go of x86/x86asm.",
		folder:  "internal/goloader/x86asm",
	},
}

// The parts of SPDX 2.3 (https://spdx.github.io/spdx-spec/v2.3/) used here.
type (
	spdxDocument struct {
		SPDXVersion   string             `json:"spdxVersion"`
		DataLicense   string             `json:"dataLicense"`
		SPDXID        string             `json:"SPDXID"`
		Name          string             `json:"name"`
		Namespace     string             `json:"documentNamespace"`
		CreationInfo  spdxCreation       `json:"creationInfo"`
		Packages      []spdxPackage      `json:"packages"`
		Relationships []spdxRelationship `json:"relationships"`
	}
	spdxCreation struct {
		Created  string   `json:"created"`
		Creators []string `json:"creators"`
	}
	spdxPackage struct {
		SPDXID        string    `json:"SPDXID"`
		Name          string    `json:"name"`
		Version       string    `json:"versionInfo"`
		Download      string    `json:"downloadLocation"`
		FilesAnalyzed bool      `json:"filesAnalyzed"`
		Concluded     string    `json:"licenseConcluded"`
		Declared      string    `json:"licenseDeclared"`
		Copyright     string    `json:"copyrightText"`
		Comment       string    `json:"comment,omitempty"`
		Purpose       string    `json:"primaryPackagePurpose,omitempty"`
		Refs          []spdxRef `json:"externalRefs"`
	}
	spdxRef struct {
		Category string `json:"referenceCategory"`
		Type     string `json:"referenceType"`
		Locator  string `json:"referenceLocator"`
	}
	spdxRelationship struct {
		Element string `json:"spdxElementId"`
		Type    string `json:"relationshipType"`
		Related string `json:"relatedSpdxElement"`
	}
)

// makeSBOM describes hgo: the modules and the version of Go recorded in the
// binary, and the code copied into this repository.
func makeSBOM(info *debug.BuildInfo) ([]byte, error) {
	const none, document, hgo = "NOASSERTION", "SPDXRef-DOCUMENT", "SPDXRef-hgo"
	doc := spdxDocument{
		SPDXVersion: "SPDX-2.3",
		DataLicense: "CC0-1.0",
		SPDXID:      document,
		Name:        "hgo " + info.Main.Version,
		Namespace:   "https://" + modulePath + "/releases/download/" + info.Main.Version + "/hgo.spdx.json",
		CreationInfo: spdxCreation{
			Created:  commitTime(info).Format(time.RFC3339), // not now: it has to be reproducible
			Creators: []string{"Tool: " + modulePath + "/internal/release"},
		},
	}
	add := func(id, download string, c component) {
		p := spdxPackage{SPDXID: id, Name: c.name, Version: c.version, Download: download, Concluded: none, Declared: c.licence, Copyright: c.copyright,
			Comment: c.comment, Refs: []spdxRef{{"PACKAGE-MANAGER", "purl", c.purl}}}
		if id == hgo {
			p.Purpose = "APPLICATION"
			doc.Relationships = append(doc.Relationships, spdxRelationship{document, "DESCRIBES", id})
		} else {
			doc.Relationships = append(doc.Relationships, spdxRelationship{hgo, "CONTAINS", id})
		}
		doc.Packages = append(doc.Packages, p)
	}
	id := func(kind, name string) string {
		return "SPDXRef-" + kind + "-" + strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' {
				return r
			}
			return '-'
		}, name)
	}

	add(hgo, "git+https://"+modulePath+"@"+setting(info, "vcs.revision"), component{
		name: modulePath, version: info.Main.Version, licence: "Apache-2.0", copyright: "Copyright 2026 Hamdi Wanis",
		purl: "pkg:golang/" + modulePath + "@" + info.Main.Version + "#cmd/hgo",
	})
	goVersion := strings.TrimPrefix(info.GoVersion, "go")
	add("SPDXRef-std", none, component{
		name: "Go standard library", version: goVersion, licence: "BSD-3-Clause", copyright: "Copyright 2009 The Go Authors",
		purl: "pkg:golang/std@" + goVersion,
	})
	for _, m := range info.Deps {
		for m.Replace != nil {
			m = m.Replace
		}
		add(id("module", m.Path), none, component{name: m.Path, version: m.Version, licence: none, copyright: none,
			purl: "pkg:golang/" + m.Path + "@" + m.Version})
	}
	for _, c := range copied {
		add(id("copy", c.folder), none, c)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	return append(data, '\n'), err
}
