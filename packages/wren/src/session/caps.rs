//! Capability matching, the same rules as finch's `caps.ts` and otter-go's
//! `HasCapability`: a held pattern grants `code` when both have the same
//! number of `:` segments and each pattern segment is `*` or equal. A bare
//! `*` grants everything.
//!
//! This only decides what to show. The API enforces every permission.

pub fn has_cap(held: &[String], code: &str) -> bool {
    held.iter().any(|pattern| {
        pattern == "*"
            || (pattern.split(':').count() == code.split(':').count()
                && pattern
                    .split(':')
                    .zip(code.split(':'))
                    .all(|(p, c)| p == "*" || p == c))
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Covers the rules pinned by finch's `caps.test.ts`.
    #[test]
    fn matches_like_finch() {
        for (held, code, want) in [
            ("inventory:sites:read", "inventory:sites:read", true),
            ("inventory:*:read", "inventory:sites:read", true),
            ("inventory:sites:*", "inventory:sites:read", true),
            ("*:*:*", "lir:pools:read", true),
            ("*", "anything", true),
            ("*", "lir:pools:read", true),
            // Segment counts must match, whatever the comment in caps.ts says.
            ("inventory:*", "inventory:sites:read", false),
            ("lir:pools:read:extra", "lir:pools:read", false),
            ("dns:*:read", "dns:zones:create", false),
            ("lir:pool*:read", "lir:pools:read", false),
            ("LIR:pools:read", "lir:pools:read", false),
            ("", "lir:pools:read", false),
        ] {
            assert_eq!(has_cap(&[held.to_owned()], code), want, "{held} -> {code}");
        }
        assert!(!has_cap(&[], "lir:pools:read"));
        assert!(has_cap(
            &["dns:*:read".into(), "lir:pools:read".into()],
            "lir:pools:read"
        ));
    }
}
