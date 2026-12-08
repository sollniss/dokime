package netfault

// SetWriteLog sets fn as the write callback of the network. fn runs with the
// lock of the network held.
func SetWriteLog(nw *Network, fn func(conn int, dir Direction, n int)) {
	nw.n.mu.Lock()
	defer nw.n.mu.Unlock()
	nw.n.writeLog = fn
}
