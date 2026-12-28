//! Status marks. Each has its own sign and text, so colour is never the only
//! difference.

use crate::api::types::{AllocationStatus, ArinStatus, RequestStatus};
use yew::prelude::*;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Tone {
    Neutral,
    Pending,
    Success,
    Warning,
    Danger,
}

#[derive(Properties, PartialEq)]
pub struct BadgeProps {
    pub tone: Tone,
    pub label: AttrValue,
}

#[component]
pub fn Badge(p: &BadgeProps) -> Html {
    let (sign, look) = match p.tone {
        Tone::Neutral => ("–", "bg-sunken text-muted"),
        Tone::Pending => ("…", "bg-pending-soft text-pending"),
        Tone::Success => ("✓", "bg-success-soft text-success"),
        Tone::Warning => ("!", "bg-warning-soft text-warning"),
        Tone::Danger => ("×", "bg-danger-soft text-danger"),
    };
    html! {
        <span class={classes!(
            "inline-flex", "items-center", "gap-1.5", "whitespace-nowrap", "@max-4xl:whitespace-normal", "rounded-sm", "px-1.5",
            "py-0.5", "text-xs", "font-semibold", look
        )}>
            <span aria-hidden="true" class="w-2 text-center font-mono">{ sign }</span>
            { &p.label }
        </span>
    }
}

#[derive(Properties, PartialEq)]
pub struct RequestStateProps {
    pub status: RequestStatus,
}

#[component]
pub fn RequestState(p: &RequestStateProps) -> Html {
    let (tone, label) = match &p.status {
        RequestStatus::PendingApproval => (Tone::Pending, "Pending".into()),
        RequestStatus::Approved => (Tone::Success, "Approved".into()),
        RequestStatus::Rejected => (Tone::Danger, "Rejected".into()),
        RequestStatus::Cancelled => (Tone::Neutral, "Cancelled".into()),
        RequestStatus::Failed => (Tone::Danger, "Failed".into()),
        RequestStatus::Unknown(s) => (Tone::Neutral, readable(s)),
    };
    html! { <Badge {tone} {label} /> }
}

#[derive(Properties, PartialEq)]
pub struct AllocationStateProps {
    pub status: AllocationStatus,
}

#[component]
pub fn AllocationState(p: &AllocationStateProps) -> Html {
    let (tone, label) = match &p.status {
        AllocationStatus::Active => (Tone::Success, "Active".into()),
        AllocationStatus::ReturnRequested => (Tone::Pending, "Return requested".into()),
        AllocationStatus::Returned => (Tone::Neutral, "Returned".into()),
        AllocationStatus::Unknown(s) => (Tone::Neutral, readable(s)),
    };
    html! { <Badge {tone} {label} /> }
}

#[derive(Properties, PartialEq)]
pub struct ArinStateProps {
    pub status: ArinStatus,
    #[prop_or_default]
    pub attempts: i32,
    /// Shown under the mark while the state is "failed".
    #[prop_or_default]
    pub last_error: Option<AttrValue>,
}

/// Registration state with ARIN, with the reason when it failed.
#[component]
pub fn ArinState(p: &ArinStateProps) -> Html {
    let (tone, label) = match &p.status {
        ArinStatus::None => (Tone::Neutral, "Not registered".into()),
        ArinStatus::Pending => (Tone::Pending, "Queued".into()),
        ArinStatus::Registered => (Tone::Success, "Registered".into()),
        ArinStatus::Failed => (Tone::Danger, "Failed".into()),
        ArinStatus::Removing => (Tone::Pending, "Removing".into()),
        ArinStatus::Removed => (Tone::Neutral, "Removed".into()),
        ArinStatus::Unknown(s) => (Tone::Neutral, readable(s)),
    };
    let reason = p
        .last_error
        .as_deref()
        .filter(|_| p.status == ArinStatus::Failed);
    html! {
        <>
            <Badge {tone} {label} />
            if let Some(reason) = reason {
                <span class="mt-1 block max-w-prose text-xs wrap-anywhere">{ without_key(reason) }</span>
            }
            if p.status == ArinStatus::Failed && p.attempts > 0 {
                <span class="mt-1 block text-xs text-muted">{ tries(p.attempts) }</span>
            }
        </>
    }
}

/// The ARIN worker stops after this many tries. A row it must not send again
/// is set to this number at once, so it is not always a true count.
const MAX_TRIES: i32 = 5;

fn tries(n: i32) -> String {
    if n >= MAX_TRIES {
        "No automatic tries left".to_owned()
    } else {
        format!("{n} of {MAX_TRIES} automatic tries used")
    }
}

/// A status this build does not know, made readable: "on_hold" as "On hold".
fn readable(status: &str) -> AttrValue {
    let text = status.replace('_', " ");
    let mut chars = text.chars();
    match chars.next() {
        Some(first) => format!("{}{}", first.to_uppercase(), chars.as_str()).into(),
        None => "Unknown".into(),
    }
}

/// Rows written before the worker stopped logging request URLs can hold the
/// ARIN API key as `?apikey=...`. Never put that on a screen.
fn without_key(error: &str) -> String {
    const KEY: &str = "apikey=";
    // ASCII case folding keeps byte positions.
    let lower = error.to_ascii_lowercase();
    let mut out = String::with_capacity(error.len());
    let mut from = 0;
    while let Some(found) = lower[from..].find(KEY) {
        let value = from + found + KEY.len();
        out.push_str(&error[from..value]);
        out.push_str("[hidden]");
        from = error[value..]
            .find(['&', '"', '\'', ' ', '#'])
            .map_or(error.len(), |end| value + end);
    }
    out.push_str(&error[from..]);
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn tries_are_a_count_only_below_the_limit() {
        assert_eq!(tries(2), "2 of 5 automatic tries used");
        assert_eq!(tries(5), "No automatic tries left");
        assert_eq!(tries(6), "No automatic tries left");
    }

    #[test]
    fn unknown_status_is_readable() {
        for (raw, want) in [("on_hold", "On hold"), ("élan", "Élan"), ("", "Unknown")] {
            assert_eq!(readable(raw), want);
        }
    }

    #[test]
    fn api_keys_are_hidden() {
        for (raw, want) in [
            ("reg-rws: 503", "reg-rws: 503"),
            (
                r#"Put "https://reg.arin.net/rest/net/X?apikey=API-1234&x=1": timeout é"#,
                r#"Put "https://reg.arin.net/rest/net/X?apikey=[hidden]&x=1": timeout é"#,
            ),
            ("é APIKEY=a apikey=b", "é APIKEY=[hidden] apikey=[hidden]"),
            ("apikey=", "apikey=[hidden]"),
        ] {
            assert_eq!(without_key(raw), want);
        }
    }
}
