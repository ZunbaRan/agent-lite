package shell

func (e *psEngine) screenAt(wx, wy float32) (float32, float32) {
	return wx - e.camX, wy - e.camY
}

func (e *psEngine) pickGround(sx, sy float32) (float32, float32) {
	return e.camX + sx, e.camY + sy
}
