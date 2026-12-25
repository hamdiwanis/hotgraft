package link

// Bases returns where the module's code starts, and what the runtime takes as
// the start of its types (a hotgraft addition, for debug information).
func (cm *CodeModule) Bases() (text, types uintptr) { return cm.module.text, cm.module.types }
