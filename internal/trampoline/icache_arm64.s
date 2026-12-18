//go:build linux

#include "textflag.h"

// func flushICache(addr uintptr, n int)
// Steps 4 bytes at a time: n is a few bytes, and every DC/IC by address acts on
// the whole cache line, so this is correct for any line size.
TEXT ·flushICache(SB), NOSPLIT, $0-16
	MOVD addr+0(FP), R0
	MOVD n+8(FP), R1
	ADD  R0, R1, R1
	MOVD R0, R2
dc:
	CMP  R1, R2
	BHS  dcdone
	WORD $0xD50B7B22 // DC CVAU, X2
	ADD  $4, R2
	B    dc
dcdone:
	DSB  $11
	MOVD R0, R2
ic:
	CMP  R1, R2
	BHS  icdone
	WORD $0xD50B7522 // IC IVAU, X2
	ADD  $4, R2
	B    ic
icdone:
	DSB  $11
	ISB  $15
	RET
