# Compliance evidence

> [!IMPORTANT]
> **These documents do not cover the whole of DCIM yet.** They cover the LIR
> service, its ARIN worker and its web app, the organization records that LIR uses,
> and the shared mechanisms these rely on: request authentication, capabilities and scopes, the audit log, and the Helm
> chart. A control that is missing here has not been assessed. It is not a claim
> that the control is met or not met.

| Document | Content |
|---|---|
| [NIST_800-53_MAPPING.md](NIST_800-53_MAPPING.md) | Control status, with code and tests as evidence |
| [AUDIT_LOGGING.md](AUDIT_LOGGING.md) | What is audited, record format, known gaps |
| [POAM.md](POAM.md) | Open gaps and proposed fixes |

They describe the state after the second of three LIR releases, with the
organization limits of chart 0.6.1: by default, users reach LIR through `lir` and `wren`. `otter-go` still serves the LIR API with the
same code, for installations whose own ingress paths lead there. The third
release removes it.

Not written yet: telemetry and audit data retention.
