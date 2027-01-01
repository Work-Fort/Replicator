package config

// Client is a caller with one token for the status, the stored files and the
// print queues of some printers.
type Client struct {
	Name                  string
	Token                 Secret
	Permissions, Printers []string
}

// Clients are the configured clients, by name.
func Clients() []Client {
	var out []Client
	for _, name := range K.MapKeys(KeyClients) {
		key := KeyClients + "." + name
		out = append(out, Client{
			Name: name, Token: NewSecret(K.String(key + ".token")),
			Permissions: stringList(key + ".permissions"), Printers: stringList(key + ".printers"),
		})
	}
	return out
}
