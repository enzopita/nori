# Identity is post-quantum, with ECDSA only for other tools

A server proves who it is with a certificate authority that signs with ML-DSA-65, which also signs the certificates of the machines. A quantum computer will be able to fake ECDSA signatures, and NIST disallows them after 2035. Nothing recorded today is at risk, because a fake signature only helps during a connection. The reason to start with ML-DSA is that every token and every agent carries the fingerprint of the authority: to change it later, everyone would sign in again and every machine would join again.

Many tools do not know ML-DSA, such as the ones with an OpenSSL older than 3.5. For them, the server has a second authority, which signs with ECDSA P-256. On each connection, the server uses ML-DSA if the other side knows it, and ECDSA if not. `nori` and the agents trust only the authority with ML-DSA, and the server accepts only the machines that it signed.

## Considered Options

- **ECDSA now, ML-DSA later**: smaller certificates, but the change would break every token and every machine in use. Rejected because now it breaks nothing.
- **Only ML-DSA**: one authority to understand, but `curl` could not call the API from many systems in use. Rejected for that.
- **One certificate with both signatures**: Go's standard library cannot make or verify it, and neither could a tool without ML-DSA.

## Consequences

- `nori ca` prints two certificates, and the whole file works with every tool. With only the one with ECDSA, a tool would refuse the server as soon as an update taught it ML-DSA.
- A tool that has the certificate with ECDSA is not protected from a quantum computer, which could pose as the server and take its access token. One that knows ML-DSA is protected if it has only the first certificate.
- The certificates of a connection take about 11 KB instead of 0.8 KB, and issuing one takes 0.7 ms instead of 0.1 ms.
