package toolsession

// EndListens is [Server.endListens], for a case that ends a session's listens
// apart from the close [Session.Retire] does after it.
func EndListens(s *Server) { s.endListens() }
