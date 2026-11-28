package puck

func (m *Module) setBrainReadyForTest(ready bool)  { m.brainReadyOverrideForTest = &ready }
func (m *Module) rearmAuthorizationExpiryForTest() { m.rearmAuthorizationExpiry() }
