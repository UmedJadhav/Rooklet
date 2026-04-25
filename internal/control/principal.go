package control

// principalKey carries the authenticated caller into service calls. The HTTP
// layer that sets it arrives in the next lesson and owns this definition.
type principalKey struct{}
