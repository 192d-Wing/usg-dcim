//! The way to finch's sign-in page and back.
//!
//! Contract: `/login?next=<path>`, where `<path>` is a percent-encoded path
//! on this origin, `/lir` or below. finch must check it again before use,
//! because anyone can write such a link.

const HOME: &str = "/lir/";
const MAX_LEN: usize = 1024;

/// Sign-in URL that returns to the given location of this app.
pub fn login_url(pathname: &str, search: &str) -> String {
    let here = format!("{pathname}{search}");
    let next = if is_return_path(&here) { &here } else { HOME };
    format!("/login?next={}", encode_component(next))
}

/// Whether `path` stays on this origin and inside this app, however a browser
/// or proxy reads it.
pub fn is_return_path(path: &str) -> bool {
    let end = path.find(['?', '#']).unwrap_or(path.len());
    let (route, rest) = path.split_at(end);
    let inside = route
        .strip_prefix("/lir")
        .is_some_and(|below| below.is_empty() || below.starts_with('/'));
    // No app path has an escape, so refusing "%" rules out hidden dots and
    // slashes. Dot segments could climb out of /lir.
    inside
        && path.len() <= MAX_LEN
        && !path.contains('\\')
        && !path.chars().any(|c| c.is_control() || c.is_whitespace())
        && !route.contains("//")
        && !route.contains('%')
        && !route.split('/').any(|s| s == "." || s == "..")
        && !rest.contains('#')
}

/// Percent-encodes everything but unreserved characters.
pub fn encode_component(s: &str) -> String {
    use std::fmt::Write;
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        if b.is_ascii_alphanumeric() || b"-._~".contains(&b) {
            out.push(char::from(b));
        } else {
            write!(out, "%{b:02X}").expect("writing to a String");
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn returns_to_the_current_screen() {
        assert_eq!(login_url("/lir/", ""), "/login?next=%2Flir%2F");
        assert_eq!(
            login_url("/lir/pools/7", "?a=1&b=2"),
            "/login?next=%2Flir%2Fpools%2F7%3Fa%3D1%26b%3D2"
        );
    }

    #[test]
    fn leaves_only_paths_below_lir() {
        for ok in [
            "/lir",
            "/lir/",
            "/lir/requests",
            "/lir?x=/../y",
            "/lir/pools/a-1",
        ] {
            assert!(is_return_path(ok), "{ok}");
        }
        for bad in [
            "",
            "/",
            "lir/",
            "/lirx",
            "/admin",
            "//evil.example/lir/",
            "/\\evil.example",
            "/lir/\\..\\admin",
            "/lir//evil.example",
            "/lir/../admin",
            "/lir/./x",
            "/lir/..",
            "/lir/%2e%2e/admin",
            "/lir/%2F%2Fevil.example",
            "/lir/a\nb",
            "/lir/a b",
            "/lir/#x",
            "https://evil.example/lir/",
            "javascript:alert(1)",
        ] {
            assert!(!is_return_path(bad), "{bad}");
            assert_eq!(login_url(bad, ""), "/login?next=%2Flir%2F", "{bad}");
        }
        assert!(!is_return_path(&format!("/lir/{}", "a".repeat(MAX_LEN))));
    }
}
