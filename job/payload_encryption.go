package job

// PayloadEncryption optionally declares a job's registration-time payload policy.
type PayloadEncryption interface {
	// RequiresPayloadEncryption reports whether plaintext deliveries are forbidden.
	RequiresPayloadEncryption() bool
}

// PayloadEncryptionRequiredFor returns false when the optional policy is absent.
func PayloadEncryptionRequiredFor(j Job) bool {
	p, ok := j.(PayloadEncryption)
	return ok && p.RequiresPayloadEncryption()
}
