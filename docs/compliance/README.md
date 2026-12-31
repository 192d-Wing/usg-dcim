# Compliance evidence

> [!IMPORTANT]
> **These documents do not cover the whole of DCIM yet.** They cover the LIR
> service, its ARIN worker and its web app, the organization records that LIR uses,
> decisions on NIC forms, which organization a site belongs to, and the shared mechanisms these rely on: request authentication, capabilities and scopes, the audit log, and the Helm
> chart. [AUDIT_LOGGING.md](AUDIT_LOGGING.md) also describes four inventory and alert events,
> and [POAM.md](POAM.md) has two entries about the asset inventory. A control that is missing here has not been assessed. It is not a claim
> that the control is met or not met.

| Document | Content |
|---|---|
| [NIST_800-53_MAPPING.md](NIST_800-53_MAPPING.md) | Control status, with code and tests as evidence |
| [AUDIT_LOGGING.md](AUDIT_LOGGING.md) | What is audited, record format, known gaps |
| [POAM.md](POAM.md) | Open gaps and proposed fixes |

They describe the state of chart 0.7.0 with images built from the same source: only `lir`
serves the LIR API, and `wren` the LIR screens. `otter-go` no longer has LIR routes.
The first images of 0.7.0 do not have the limits on decisions described here, and do not
release the block when a return is confirmed.

Not written yet: telemetry and audit data retention.
