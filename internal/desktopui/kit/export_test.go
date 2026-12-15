package kit

// ForgetRasters empties Raster's cache, for a test that counts the drawing
// it does and may run more than once in a process.
func ForgetRasters() {
	rasters.mu.Lock()
	defer rasters.mu.Unlock()

	rasters.drawn = nil
	rasters.order = nil
}
