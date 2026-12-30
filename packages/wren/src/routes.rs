//! Routes, who may open them, the section navigation, and in-app links.
//!
//! Hiding a screen is a convenience. The API enforces every permission.

use crate::base::use_base;
use yew::prelude::*;
use yew_router::prelude::*;

#[derive(Clone, Debug, PartialEq, Eq, Routable)]
pub enum Route {
    #[at("/")]
    Home,
    #[at("/request")]
    Request,
    #[at("/requests")]
    Requests,
    #[at("/allocations")]
    Allocations,
    #[at("/approvals")]
    Approvals,
    #[at("/pools")]
    Pools,
    #[at("/pools/:id")]
    Pool { id: String },
    #[at("/unassigned")]
    Unassigned,
    #[not_found]
    #[at("/404")]
    NotFound,
}

/// A titled group of screens in the navigation.
pub struct Section {
    pub label: &'static str,
    pub routes: &'static [Route],
}

pub const SECTIONS: &[Section] = &[
    Section {
        label: "My space",
        routes: &[Route::Request, Route::Requests, Route::Allocations],
    },
    Section {
        label: "Registry",
        routes: &[Route::Approvals, Route::Pools, Route::Unassigned],
    },
];

impl Route {
    pub fn title(&self) -> &'static str {
        match self {
            Self::Home => "LIR",
            Self::Request => "Request space",
            Self::Requests => "My requests",
            Self::Allocations => "Allocations",
            Self::Approvals => "Approvals",
            Self::Pools => "Pools",
            Self::Pool { .. } => "Pool",
            Self::Unassigned => "Unassigned",
            Self::NotFound => "Page not found",
        }
    }

    /// Capabilities that open this screen: one of each group. The rules match
    /// the React screens this app replaces.
    fn needs(&self) -> &'static [&'static [&'static str]] {
        match self {
            Self::Home | Self::NotFound => &[],
            Self::Request => &[&["lir:requests:create"]],
            Self::Requests => &[&["lir:requests:read"]],
            Self::Allocations => &[&["lir:allocations:read"]],
            Self::Approvals => &[&["lir:requests:approve", "lir:requests:reject"]],
            Self::Pools | Self::Pool { .. } => &[&["lir:pools:read"]],
            // Used to be a tab inside finch's IPAM page, behind that page's
            // own capability.
            Self::Unassigned => &[&["lir:allocations:read"], &["ipam:subnets:read"]],
        }
    }

    /// Whether a user may open this screen. `can` tests one capability.
    pub fn permitted(&self, can: impl Fn(&str) -> bool) -> bool {
        self.missing(can).is_none()
    }

    /// The permissions a user lacks for this screen, in words.
    pub fn missing(&self, can: impl Fn(&str) -> bool) -> Option<String> {
        let groups: Vec<String> = self
            .needs()
            .iter()
            .filter(|group| !group.iter().any(|c| can(c)))
            .map(|group| group.join(" or "))
            .collect();
        (!groups.is_empty()).then(|| groups.join(" and "))
    }

    /// The navigation entry this route belongs to.
    pub fn nav_entry(&self) -> Self {
        match self {
            Self::Pool { .. } => Self::Pools,
            other => other.clone(),
        }
    }
}

/// Where `/` leads: Approvals for those who decide requests, otherwise the
/// first screen the user may open. `None` means the user has no LIR access.
/// `unlimited` tests a capability without a scope limit, which deciding needs.
pub fn home(can: impl Fn(&str) -> bool, unlimited: impl Fn(&str) -> bool) -> Option<Route> {
    if Route::Approvals.permitted(unlimited) {
        return Some(Route::Approvals);
    }
    SECTIONS
        .iter()
        .flat_map(|s| s.routes)
        .find(|r| r.permitted(&can))
        .cloned()
}

/// The route for a path relative to the mount point, as sent by the console
/// (`/pools/7?x=1`). `None` if it is not a safe relative path.
pub fn from_console_path(path: &str) -> Option<Route> {
    if !path.starts_with('/') || path.starts_with("//") || path.contains('\\') {
        return None;
    }
    let path = path.split(['?', '#']).next().unwrap_or(path);
    Route::recognize(path)
}

#[derive(Properties, PartialEq)]
pub struct AppLinkProps {
    pub to: Route,
    #[prop_or_default]
    pub class: Classes,
    /// Marks the link as the current page for assistive technology.
    #[prop_or_default]
    pub current: bool,
    /// Runs after an in-app navigation.
    #[prop_or_default]
    pub onnavigate: Callback<()>,
    pub children: Html,
}

/// Link to a screen. It is a real `href`, so opening in a new tab works; a
/// plain click navigates in place and moves focus to the new content.
#[component]
pub fn AppLink(p: &AppLinkProps) -> Html {
    let base = use_base();
    let navigator = use_navigator().expect("AppLink is inside the router");
    let onclick = {
        let (to, onnavigate) = (p.to.clone(), p.onnavigate.clone());
        Callback::from(move |e: MouseEvent| {
            if e.button() != 0 || e.meta_key() || e.ctrl_key() || e.shift_key() || e.alt_key() {
                return;
            }
            e.prevent_default();
            navigator.push(&to);
            focus_main();
            onnavigate.emit(());
        })
    };
    html! {
        <a
            href={format!("{}{}", base.router(), p.to.to_path())}
            class={p.class.clone()}
            aria-current={p.current.then_some("page")}
            {onclick}
        >
            { p.children.clone() }
        </a>
    }
}

/// Moves focus to the main region. Call it only after a user action: when
/// embedded, taking focus on load would pull it out of the console.
pub fn focus_main() {
    use wasm_bindgen::JsCast;
    let main = web_sys::window()
        .and_then(|w| w.document())
        .and_then(|d| d.get_element_by_id("main"))
        .and_then(|e| e.dyn_into::<web_sys::HtmlElement>().ok());
    if let Some(main) = main {
        // Failing to focus is harmless.
        let _ = main.focus();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn with<'a>(caps: &'a [&'a str]) -> impl Fn(&str) -> bool + 'a {
        move |c| caps.contains(&c)
    }

    #[test]
    fn deep_links_are_recognized() {
        let id = "0b9d6c1e-0000-4000-8000-000000000001";
        for (path, route) in [
            ("/", Route::Home),
            ("/request", Route::Request),
            ("/requests", Route::Requests),
            ("/allocations", Route::Allocations),
            ("/approvals", Route::Approvals),
            ("/pools", Route::Pools),
            (
                "/pools/0b9d6c1e-0000-4000-8000-000000000001",
                Route::Pool { id: id.into() },
            ),
            ("/unassigned", Route::Unassigned),
            ("/nope", Route::NotFound),
            ("/pools/a/b", Route::NotFound),
        ] {
            assert_eq!(Route::recognize(path), Some(route), "{path}");
        }
    }

    #[test]
    fn console_paths() {
        assert_eq!(from_console_path("/pools?site=1#x"), Some(Route::Pools));
        assert_eq!(from_console_path("/"), Some(Route::Home));
        for bad in [
            "",
            "pools",
            "//evil.example/pools",
            "/\\evil.example",
            "https://evil.example/",
        ] {
            assert_eq!(from_console_path(bad), None, "{bad}");
        }
    }

    #[test]
    fn home_prefers_approvals_then_first_permitted() {
        let free = |held: &[&str]| home(with(held), with(held));
        assert_eq!(home(|_| true, |_| true), Some(Route::Approvals));
        assert_eq!(
            free(&["lir:requests:create", "lir:requests:reject"]),
            Some(Route::Approvals)
        );
        assert_eq!(free(&["lir:requests:create"]), Some(Route::Request));
        assert_eq!(free(&["lir:pools:read"]), Some(Route::Pools));
        assert_eq!(free(&[]), None);
    }

    #[test]
    fn home_is_approvals_only_for_those_who_decide() {
        let limited = |held: &[&str]| home(with(held), |_| false);
        assert_eq!(home(|_| true, |_| false), Some(Route::Request));
        assert_eq!(
            limited(&["lir:requests:approve", "lir:pools:read"]),
            Some(Route::Approvals),
            "the first screen of the navigation they may open"
        );
        assert_eq!(
            limited(&["lir:requests:approve", "lir:allocations:read"]),
            Some(Route::Allocations)
        );
    }

    #[test]
    fn unassigned_needs_both_capabilities() {
        let r = Route::Unassigned;
        assert!(!r.permitted(with(&["lir:allocations:read"])));
        assert!(!r.permitted(with(&["ipam:subnets:read"])));
        assert!(r.permitted(with(&["lir:allocations:read", "ipam:subnets:read"])));
    }

    #[test]
    fn missing_names_what_is_lacking() {
        let missing = |r: Route, held: &[&str]| r.missing(with(held));
        assert_eq!(
            missing(Route::Approvals, &[]).as_deref(),
            Some("lir:requests:approve or lir:requests:reject")
        );
        assert_eq!(missing(Route::Approvals, &["lir:requests:reject"]), None);
        assert_eq!(
            missing(Route::Unassigned, &["lir:allocations:read"]).as_deref(),
            Some("ipam:subnets:read")
        );
        assert_eq!(missing(Route::Home, &[]), None);
    }

    #[test]
    fn every_screen_is_in_the_navigation_once() {
        let nav: Vec<_> = SECTIONS.iter().flat_map(|s| s.routes).collect();
        assert_eq!(nav.len(), 6);
        for r in &nav {
            assert_eq!(nav.iter().filter(|o| o == &r).count(), 1, "{r:?}");
            assert_eq!(&r.nav_entry(), *r);
        }
    }
}
