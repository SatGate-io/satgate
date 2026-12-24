# Test data

`receipt.json`, `pack.json`, `pack-of-two.json`, `signatures.json`, `signatures-second.json` and `jwks.json` are synthetic. `go test -run TestWriteFixtures -update` writes them with new keys and keeps only the public halves. No issuer uses these keys.

The `acvp-*.json` files are a selection of NIST's signature verification cases, with their values unchanged, from [usnistgov/ACVP-Server](https://github.com/usnistgov/ACVP-Server) at commit `c719d09ba78c58c8a2083f0967c23fafb2e088bc`, `gen-val/json-files/<set>/prompt.json` and `expectedResults.json` (external interface, pure):

| File | Set | Vector set, group | Accepted cases | Refused cases |
| --- | --- | --- | --- | --- |
| `acvp-ML-DSA-65.json` | `ML-DSA-sigVer-FIPS204` | 42, 3 | 32, 44 | 33, 38, 40 |
| `acvp-SLH-DSA-SHA2-128s.json` | `SLH-DSA-sigVer-FIPS205` | 53, 19 | 258, 263 | 256, 260, 261, 266 |
