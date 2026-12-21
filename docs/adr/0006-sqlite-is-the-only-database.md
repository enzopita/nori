# SQLite is the only database

The server stores everything in one SQLite file, with secrets encrypted by a key kept in a separate file. Nori has a single server by design, so a client-server database would add a service to install, update and feed with memory without solving a problem we have. Keeping the key apart means that a leaked database backup does not reveal the secrets.
