#include "textflag.h"

// func flushICache(addr uintptr, n int)
// Steps by the smallest data and instruction cache lines, read from CTR_EL0
// (Linux lets user space read it).
TEXT ·flushICache(SB), NOSPLIT, $0-16
	MOVD addr+0(FP), R0
	MOVD n+8(FP), R1
	ADD  R0, R1, R1
	MRS  CTR_EL0, R3
	// D-cache line: 4 << CTR_EL0.DminLine (bits 19:16) bytes.
	UBFX $16, R3, $4, R4
	MOVD $4, R5
	LSL  R4, R5, R5
	SUB  $1, R5, R7
	BIC  R7, R0, R2
dc:
	CMP  R1, R2
	BHS  dcdone
	WORD $0xD50B7B22 // DC CVAU, X2
	ADD  R5, R2
	B    dc
dcdone:
	DSB  $11
	// I-cache line: 4 << CTR_EL0.IminLine (bits 3:0) bytes.
	AND  $15, R3, R4
	MOVD $4, R6
	LSL  R4, R6, R6
	SUB  $1, R6, R7
	BIC  R7, R0, R2
ic:
	CMP  R1, R2
	BHS  icdone
	WORD $0xD50B7522 // IC IVAU, X2
	ADD  R6, R2
	B    ic
icdone:
	DSB  $11
	ISB  $15
	RET
