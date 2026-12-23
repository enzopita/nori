package app

// Confidential is what an agent needs to carry out an order, and nobody may see. It is
// apart from the order, because the agent writes the order down, and never this. The
// server sends it for one use, when it lets the agent begin, and keeps it encrypted.
type Confidential struct {
	// Registry is the credential of the project for the registry of the image, if it
	// has one and the machine still has to download the image.
	Registry *RegistryCredential `json:"registry,omitempty"`
	// RegistryLater says that the project has that credential, and that the machine can have
	// the image already. The server sends the credential once the download begins.
	RegistryLater bool `json:"registry_later,omitempty"`
	// Registries are the credentials of the project for the images of Download, by the
	// registry.
	Registries map[string]RegistryCredential `json:"registries,omitempty"`
	// Secrets are the values of the secrets that the document of the order uses, by
	// name.
	Secrets map[string]Hidden `json:"secrets,omitempty"`
}

// RegistryCredential is what a registry asks for before it gives a private image.
type RegistryCredential struct {
	User     string `json:"user"`
	Password Hidden `json:"password"`
}
