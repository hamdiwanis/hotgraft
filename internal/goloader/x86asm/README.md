# x86asm

The x86 instruction decoder from `golang.org/x/arch/x86/x86asm`
(v0.18.1-0.20250605182141-b2f4e2807dec): `decode.go`, `inst.go` and
`tables.go`, unchanged. The loader only decodes instructions to find
relocation sites, so the assembly formatters (`gnu.go`, `intel.go`,
`plan9x.go`) and tests are left out. Vendored so that the agent, which is
added to the user's build, has no module dependencies to resolve there.
BSD-style licence: see LICENSE.
