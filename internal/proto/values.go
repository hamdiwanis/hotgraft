package proto

// Value is a variable whose initial value changed. The compiler laid out the
// value before and after, so no code has to run to make it.
type Value struct {
	Name string `json:"name"` // of the symbol
	// Old is the value the program was given last, as the memory it takes:
	// the variable first, then the data the compiler made for it that it
	// points to, directly or not. A variable that no longer holds this was
	// changed by the program, and stays as it is.
	Old []Block `json:"old"`
	// Shrinks means that a string or a slice gets shorter, or that something
	// goes away. Code that checked the old value and then uses the variable
	// again would panic, so no function that refers to it may be under way.
	Shrinks bool `json:"shrinks,omitempty"`
}

// Block is a piece of memory. The pointers in it are zero in Data and listed
// in Refs.
type Block struct {
	Data []byte `json:"data"`
	Refs []Ref  `json:"refs,omitempty"`
}

// Ref is a pointer in a Block, at offset Off. It points to one of:
type Ref struct {
	Off   int `json:"off"`
	Block int `json:"block,omitempty"` // another block of the value, by index, plus Add
	// Keep is for a pointer to a Block that the new value has too, with an
	// object of the same type, or a slice's array with the same elements. The
	// pointer stays, and the object gets its new contents, so that code which
	// has the pointer sees them as well.
	Keep bool `json:"keep,omitempty"`
	// Same is for a pointer to Keep whose Block does not change, nor anything
	// it points to: there is nothing to write.
	Same bool   `json:"same,omitempty"`
	Func string `json:"func,omitempty"` // a function value without captured variables
	Sym  string `json:"sym,omitempty"`  // a variable, a type or the like, plus Add
	Add  int    `json:"add,omitempty"`
}

// Init is a function in Object, without parameters or results, that gives new
// variables their initial value. hgo generated it (internal/diff/inits.go).
type Init struct {
	Func string   `json:"func"`
	Vars []string `json:"vars"`
	// Closures are the function's own, by their names in Object, with the names
	// that they have in the code of the package itself.
	Closures map[string]string `json:"closures,omitempty"`
	// Reads are variables that must still have their initial value, Old: the
	// functions use them.
	Reads []Value `json:"reads,omitempty"`
	// Uses are variables of the program that the function may use. They must be
	// as they were when main began.
	Uses []Again `json:"uses,omitempty"`
	// Dir, Env and Local are set if it may use the working directory, the
	// environment variables or time.Local. These have to be the same too.
	Dir   bool `json:"dir,omitempty"`
	Env   bool `json:"env,omitempty"`
	Local bool `json:"local,omitempty"`
	// Unset are variables without an initial value that the package's init
	// refers to, to compute that of others. If the program was linked without
	// one, it is zero, and init has not set it.
	Unset []string `json:"unset,omitempty"`
	// Again are those of Vars that the program has, and that get their initial
	// value again because that changed. They get it with the rest of the patch:
	// until then, the functions of the package's Inits share a copy of each.
	Again []Again `json:"again,omitempty"`
}

// Again is a variable whose initial value is computed again.
type Again struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"type,omitempty"` // the symbol of its type
	// Error means that it is an error that errors.New or fmt.Errorf made. Others
	// may compare with it, so it stays the same one, with another text.
	Error bool `json:"error,omitempty"`
	// Text means that it is a string, and Shrinks that code which has looked at
	// the old value may find less in the new one (Value.Shrinks).
	Text    bool `json:"text,omitempty"`
	Shrinks bool `json:"shrinks,omitempty"`
}
