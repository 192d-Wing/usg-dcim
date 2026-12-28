//! What can go wrong with a call, and the words for it.

use serde_json::Value;
use std::fmt;

/// Longest server message shown, in characters.
const MAX_DETAIL: usize = 500;

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ApiError {
    /// The server could not be reached, and nothing was changed.
    Offline,
    /// A write was sent, but its outcome is unknown. Never repeat it without
    /// looking first.
    Unconfirmed,
    /// A write was refused because the session had expired. The session is
    /// good again; the user decides whether to send the write once more.
    SessionRenewed,
    /// The session is over. The session screens take over; pages show nothing.
    SessionEnded,
    /// 403 naming the capability the user lacks.
    MissingCapability(String),
    /// Any other refusal, with the server's own explanation if it gave one.
    Http { status: u16, detail: Option<String> },
    /// A success answer that does not match the expected JSON.
    Unreadable,
}

impl ApiError {
    pub fn from_reply(status: u16, body: &str) -> Self {
        let body: Value = serde_json::from_str(body).unwrap_or_default();
        // Capability refusals nest an object: {"detail":{"error":{...}}}.
        let error = &body["detail"]["error"];
        if status == 403
            && error["code"] == "missing_capability"
            && let Some(capability) = error["message"].as_str()
        {
            return Self::MissingCapability(clean(capability));
        }
        let detail = body["detail"]
            .as_str()
            .or(error["message"].as_str())
            .map(clean)
            .filter(|d| !d.is_empty());
        Self::Http { status, detail }
    }

    pub fn not_found() -> Self {
        Self::Http {
            status: 404,
            detail: None,
        }
    }

    pub fn is_not_found(&self) -> bool {
        matches!(self, Self::Http { status: 404, .. })
    }

    /// After a refused or lost change: whether the data on screen may be old.
    pub fn is_outdated(&self) -> bool {
        matches!(
            self,
            Self::Unconfirmed
                | Self::Http {
                    status: 404 | 409,
                    ..
                }
        )
    }

    /// Whether loading the same thing again could help.
    pub fn can_retry(&self) -> bool {
        match self {
            Self::MissingCapability(_) | Self::SessionEnded => false,
            Self::Http { status, .. } => !matches!(status, 400 | 403 | 404 | 413 | 422),
            _ => true,
        }
    }
}

/// Plain, bounded text. Yew escapes it when it is shown.
fn clean(s: &str) -> String {
    let mut out: String = s
        .chars()
        .map(|c| if c.is_control() { ' ' } else { c })
        .take(MAX_DETAIL)
        .collect();
    out.truncate(out.trim_end().len());
    out
}

impl fmt::Display for ApiError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Offline => f.write_str(
                "The server could not be reached. Check your connection and try again.",
            ),
            Self::Unconfirmed => f.write_str(
                "The server did not confirm the change. It may have been saved. Check the current state before you try again.",
            ),
            Self::SessionRenewed => f.write_str(
                "Your session had expired and is now renewed. Nothing was changed. Submit again to continue.",
            ),
            Self::SessionEnded => f.write_str("Your session has ended."),
            Self::MissingCapability(c) => {
                write!(f, "Your account does not have the permission {c}.")
            }
            Self::Http {
                detail: Some(d), ..
            } => f.write_str(d),
            Self::Http { status, .. } => match status {
                403 => f.write_str("Your account may not do this."),
                404 => f.write_str("This item does not exist, or you may not see it."),
                409 => f.write_str("Someone else changed this item. Reload and try again."),
                // A proxy refuses it before the API sees it, maybe as HTML.
                413 => f.write_str(
                    "This is too long to send: the limit is 1 MiB. Nothing was changed. Shorten the text.",
                ),
                429 => f.write_str("Too many requests. Wait a moment and try again."),
                _ => write!(f, "The server could not handle the request (error {status})."),
            },
            Self::Unreadable => f.write_str(
                "The server sent an answer this page does not understand. Reload the page.",
            ),
        }
    }
}

impl std::error::Error for ApiError {}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn odd_bodies_fall_back_to_the_status() {
        for body in [
            "",
            "<html>502</html>",
            "null",
            "[]",
            r#"{"detail":7}"#,
            r#"{"detail":" "}"#,
        ] {
            assert_eq!(
                ApiError::from_reply(500, body),
                ApiError::Http {
                    status: 500,
                    detail: None
                },
                "{body}"
            );
        }
    }

    #[test]
    fn too_long_is_explained_and_not_repeated() {
        let html = "<html><head><title>413 Request Entity Too Large</title></head></html>";
        let e = ApiError::from_reply(413, html);
        assert!(!e.can_retry());
        assert!(e.to_string().contains("1 MiB"), "{e}");
    }

    #[test]
    fn refused_values_are_explained_in_the_servers_words() {
        for text in [
            "a value is longer than allowed",
            "a value contains a character that cannot be stored",
            "a value is not allowed here",
        ] {
            let e = ApiError::from_reply(422, &format!(r#"{{"detail":"{text}"}}"#));
            assert_eq!(e.to_string(), text);
            assert!(!e.can_retry() && !e.is_outdated(), "{text}");
        }
    }

    #[test]
    fn server_text_is_bounded_and_single_line() {
        let body = format!(r#"{{"detail":"a\nb{}"}}"#, "x".repeat(2000));
        let ApiError::Http {
            detail: Some(d), ..
        } = ApiError::from_reply(400, &body)
        else {
            panic!("no detail");
        };
        assert!(d.starts_with("a bx"));
        assert_eq!(d.chars().count(), MAX_DETAIL);
    }
}
