package backup

func (h *Held) Holds(name string) bool { return h.holds(name) }
