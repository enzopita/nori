package app

// Confidential is what an agent needs to carry out an order, and nobody may see. It is
// apart from the order, because the agent writes the order down, and never this. The
// server sends it for one use, when it lets the agent begin, and keeps it encrypted.
type Confidential struct {
	// Registry is the credential of the project for the registry of the image, if it
	// has one and the machine still has to download the image.
	Registry *RegistryCredential `json:"registry,omitempty"`
}

// RegistryCredential is what a registry asks for before it gives a private image.
type RegistryCredential struct {
	User     string `json:"user"`
	Password Hidden `json:"password"`
}
