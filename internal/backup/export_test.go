package backup

func (h *Held) Holds(name string) bool { return h.holds(name) }

func (s *Service) SetLink(link func(oldname, newname string) error) { s.link = link }
