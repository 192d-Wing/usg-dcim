//! App frame: mount point, console link, top bar, section navigation and the
//! screen for the current route.

use crate::base::{Base, is_framed, use_base};
use crate::components::{Announcer, Loading};
use crate::pages::{self, PendingProvider, use_pending};
use crate::routes::{AppLink, Route, SECTIONS, focus_main, from_console_path, home};
use crate::session::{
    HandshakeFailed, NotFramed, Phase, Session, SessionProvider, SessionScreen, use_session,
    use_session_state,
};
use console_sdk::hooks::{
    ConsoleProvider, ConsoleStatus, path_changed, set_breadcrumbs, set_title, use_console_navigate,
    use_console_status, use_console_theme,
};
use wasm_bindgen::JsCast;
use web_sys::HtmlSelectElement;
use yew::prelude::*;
use yew_router::prelude::*;

#[component]
pub fn App() -> Html {
    let base = *use_memo((), |()| Base::from_document());
    let content = match base {
        Base::Standalone => html! { <SessionProvider><Frame /></SessionProvider> },
        // Never standalone credentials here: outside the console there is
        // nothing to show but a way in.
        Base::Embedded if !is_framed() => html! { <Bare><NotFramed /></Bare> },
        Base::Embedded => html! { <InConsole /> },
    };
    html! {
        <ContextProvider<Base> context={base}>
            <BrowserRouter basename={base.router()}>{ content }</BrowserRouter>
        </ContextProvider<Base>>
    }
}

/// Connects to the console. Trying again starts over with a new provider,
/// which asks the gateway for its context again.
#[component]
fn InConsole() -> Html {
    let attempt = use_state(|| 0_u32);
    let onretry = {
        let attempt = attempt.clone();
        Callback::from(move |()| attempt.set(*attempt + 1))
    };
    html! {
        <ConsoleProvider key={*attempt}>
            <ConsoleLink />
            <ConsoleGate {onretry} />
        </ConsoleProvider>
    }
}

#[derive(Properties, PartialEq)]
struct ConsoleGateProps {
    onretry: Callback<()>,
}

/// Holds everything back until the console has answered.
#[component]
fn ConsoleGate(p: &ConsoleGateProps) -> Html {
    match use_console_status() {
        ConsoleStatus::Connected => html! { <SessionProvider><Frame /></SessionProvider> },
        ConsoleStatus::Connecting => {
            html! { <Bare><Loading label="Connecting to the console" /></Bare> }
        }
        // "Standalone" is the SDK's word for "no answer". A late answer still
        // turns this into Connected.
        ConsoleStatus::Standalone | ConsoleStatus::Failed(_) => {
            html! { <Bare><HandshakeFailed onretry={p.onretry.clone()} /></Bare> }
        }
    }
}

/// Page without navigation, while there is no session.
#[component]
fn Bare(p: &yew::html::ChildrenProps) -> Html {
    html! {
        <main id="main" tabindex="-1" class="px-4 py-5 md:px-8 md:py-6">{ p.children.clone() }</main>
    }
}

/// Keeps theme and location in step with the console shell.
#[component]
fn ConsoleLink() -> Html {
    use_console_theme();

    let navigator = use_navigator().expect("inside the router");
    let onconsole = use_callback((), move |path: String, ()| {
        if let Some(route) = from_console_path(&path) {
            navigator.push(&route);
        }
    });
    use_console_navigate(onconsole);

    let route = use_route::<Route>();
    let status = use_console_status();
    use_effect_with((route, status), |(route, _)| {
        if let Some(route) = route {
            path_changed(&route.to_path());
            set_title(route.title());
            match route {
                Route::Home => set_breadcrumbs(&[]),
                Route::Pool { .. } => {
                    set_breadcrumbs(&[(Route::Pools.title(), "/pools"), (route.title(), "")]);
                }
                _ => set_breadcrumbs(&[(route.title(), "")]),
            }
        }
    });
    Html::default()
}

#[component]
fn Frame() -> Html {
    let base = use_base();
    let phase = use_session_state().phase;
    let route = use_route::<Route>().unwrap_or(Route::NotFound);
    use_effect_with(route.title(), |title| {
        if let Some(d) = web_sys::window().and_then(|w| w.document()) {
            d.set_title(&match *title {
                "LIR" => "LIR".to_owned(),
                t => format!("{t} - LIR"),
            });
        }
    });
    html! {
        <div class="flex min-h-dvh flex-col">
            <button
                type="button"
                class="sr-only focus:not-sr-only focus:fixed focus:left-2 focus:top-2 focus:z-10 \
                       focus:rounded focus:bg-accent focus:px-3 focus:py-2 focus:text-on-accent"
                onclick={|_| focus_main()}
            >
                { "Skip to content" }
            </button>
            if base == Base::Standalone {
                <TopBar email={match &phase {
                    Phase::Ready(session) => session.identity.email.clone(),
                    _ => None,
                }} />
            }
            if let Phase::Ready(session) = phase {
                <ContextProvider<Session> context={session}>
                    <PendingProvider>
                    <div class="flex grow flex-col md:flex-row">
                        <SectionNav current={route.nav_entry()} />
                        <main id="main" tabindex="-1" class="min-w-0 grow px-4 py-5 md:px-8 md:py-6">
                            <Announcer><Screen {route} /></Announcer>
                        </main>
                    </div>
                    </PendingProvider>
                </ContextProvider<Session>>
            } else {
                <Bare><SessionScreen /></Bare>
            }
        </div>
    }
}

#[derive(Properties, PartialEq)]
struct TopBarProps {
    /// Who is signed in, once known.
    email: Option<AttrValue>,
}

#[component]
fn TopBar(p: &TopBarProps) -> Html {
    let link = "rounded px-2 py-1 text-muted hover:text-ink hover:underline";
    html! {
        <header class="flex flex-wrap items-center gap-x-4 gap-y-1 border-b border-line bg-raised px-4 py-2 md:px-5">
            <span class="text-base font-semibold">{ "LIR" }</span>
            // Other apps on this origin: full page loads, not routes.
            <a href="/" class={link}>{ "Back to DCIM" }</a>
            <div class="ml-auto flex items-center gap-3">
                <ThemePicker />
                if let Some(email) = &p.email {
                    <span class="hidden wrap-anywhere sm:inline">{ email }</span>
                }
                // finch's page: it revokes the token, clears its storage and
                // ends the identity provider's session.
                <a href="/logout" class={link}>{ "Sign out" }</a>
            </div>
        </header>
    }
}

const THEME_KEY: &str = "wren.theme";

fn saved_theme() -> Option<String> {
    let storage = web_sys::window()?.local_storage().ok()??;
    let theme = storage.get_item(THEME_KEY).ok()??;
    matches!(theme.as_str(), "light" | "dark").then_some(theme)
}

/// Standalone only: the console owns the theme when embedded.
#[component]
fn ThemePicker() -> Html {
    // "" follows the operating system.
    let theme = use_state(|| saved_theme().unwrap_or_default());
    use_effect_with((*theme).clone(), |theme| {
        let Some(window) = web_sys::window() else {
            return;
        };
        // The theme still applies when storage is blocked; it is just not kept.
        let storage = window.local_storage().ok().flatten();
        let root = window.document().and_then(|d| d.document_element());
        if theme.is_empty() {
            let _ = storage.map(|s| s.remove_item(THEME_KEY));
            let _ = root.map(|r| r.remove_attribute("data-theme"));
        } else {
            let _ = storage.map(|s| s.set_item(THEME_KEY, theme));
            let _ = root.map(|r| r.set_attribute("data-theme", theme));
        }
    });
    let onchange = {
        let theme = theme.clone();
        Callback::from(move |e: Event| {
            if let Some(s) = e
                .target()
                .and_then(|t| t.dyn_into::<HtmlSelectElement>().ok())
            {
                theme.set(s.value());
            }
        })
    };
    html! {
        <label class="flex items-center gap-2 text-muted">
            { "Theme" }
            <select class="rounded border border-control bg-raised px-2 py-1 text-ink" {onchange}>
                { for [("", "System"), ("light", "Light"), ("dark", "Dark")].map(|(value, label)| html! {
                    <option {value} selected={*theme == value}>{ label }</option>
                }) }
            </select>
        </label>
    }
}

#[derive(Properties, PartialEq)]
struct SectionNavProps {
    current: Route,
}

/// Screens grouped by task. Below the `md` breakpoint it folds behind a
/// button that names the current screen.
#[component]
fn SectionNav(p: &SectionNavProps) -> Html {
    let session = use_session();
    let waiting = use_pending().count.filter(|n| *n > 0);
    let open = use_state(|| false);
    let toggle = {
        let open = open.clone();
        Callback::from(move |_| open.set(!*open))
    };
    let close = {
        let open = open.clone();
        Callback::from(move |()| open.set(false))
    };
    let sections = SECTIONS.iter().filter_map(|section| {
        let links: Vec<Html> = section
            .routes
            .iter()
            .filter(|r| r.permitted(|c| session.can(c)))
            .map(|r| {
                let current = *r == p.current;
                let look = if current {
                    "border-accent bg-accent-soft font-semibold text-ink"
                } else {
                    "border-transparent text-muted hover:border-control hover:text-ink"
                };
                html! {
                    <li key={r.title()}>
                        <AppLink
                            to={r.clone()}
                            {current}
                            onnavigate={close.clone()}
                            class={classes!("block", "border-l-4", "py-1.5", "pl-3", "pr-4", look)}
                        >
                            { r.title() }
                            if let Some(n) = waiting.filter(|_| *r == Route::Approvals) {
                                { " " }
                                <span class="ml-1 rounded-sm bg-pending-soft px-1.5 text-xs font-semibold text-pending tabular-nums">
                                    { n }<span class="sr-only">{ " waiting" }</span>
                                </span>
                            }
                        </AppLink>
                    </li>
                }
            })
            .collect();
        (!links.is_empty()).then(|| {
            html! {
                <div key={section.label} class="py-2">
                    <h2 class="px-4 pb-1 text-xs font-semibold text-ink">{ section.label }</h2>
                    <ul>{ for links }</ul>
                </div>
            }
        })
    });
    html! {
        <nav aria-label="LIR" class="border-b border-line bg-raised md:w-48 md:shrink-0 md:border-b-0 md:border-r">
            <button
                type="button"
                class="flex w-full items-center justify-between px-4 py-2.5 font-semibold md:hidden"
                aria-expanded={open.to_string()}
                aria-controls="sections"
                onclick={toggle}
            >
                { p.current.title() }
                <span class="font-normal text-muted">{ if *open { "Close" } else { "All screens" } }</span>
            </button>
            <div id="sections" class={classes!("pb-2", "md:block", "md:py-2", (!*open).then_some("hidden"))}>
                { for sections }
            </div>
        </nav>
    }
}

#[derive(Properties, PartialEq)]
struct ScreenProps {
    route: Route,
}

/// The content for a route, if the user may open it.
#[component]
fn Screen(p: &ScreenProps) -> Html {
    let session = use_session();
    let route = &p.route;
    if let Some(missing) = route.missing(|c| session.can(c)) {
        return html! {
            <>
                <h1 class="text-xl font-semibold">{ route.title() }</h1>
                <p class="mt-2 max-w-prose">
                    { "Your account may not open this screen. It needs the permission " }
                    <code class="font-mono wrap-anywhere">{ missing }</code>{ "." }
                </p>
                <p class="mt-1 text-muted">{ "Ask a DCIM administrator for access." }</p>
            </>
        };
    }
    match route {
        Route::Home => html! { <HomeScreen /> },
        Route::NotFound => html! {
            <>
                <h1 class="text-xl font-semibold">{ route.title() }</h1>
                <p class="mt-2 text-muted">{ "There is no LIR screen at this address." }</p>
                <p class="mt-4">
                    <AppLink to={Route::Home} class="text-accent underline hover:text-accent-hover">
                        { "Go to the LIR start page" }
                    </AppLink>
                </p>
            </>
        },
        Route::Request => html! { <pages::RequestSpace /> },
        Route::Requests => html! { <pages::Requests /> },
        Route::Allocations => html! { <pages::Allocations /> },
        Route::Approvals => html! { <pages::Approvals /> },
        Route::Pools => html! { <pages::Pools /> },
        // Keyed: another pool starts with fresh forms.
        Route::Pool { id } => html! { <pages::PoolPage key={id.clone()} id={id.clone()} /> },
        Route::Unassigned => html! { <pages::Unassigned /> },
    }
}

/// `/` replaces itself with the user's first screen, so Back still leaves.
#[component]
fn HomeScreen() -> Html {
    let navigator = use_navigator().expect("inside the router");
    let session = use_session();
    let target = home(|c| session.can(c), |c| session.identity.can_unlimited(c));
    use_effect_with(target.clone(), move |target| {
        if let Some(route) = target {
            navigator.replace(route);
        }
    });
    if target.is_some() {
        return Html::default();
    }
    html! {
        <>
            <h1 class="text-xl font-semibold">{ "No LIR access" }</h1>
            <p class="mt-2 text-muted">
                { "Your account has no LIR permissions. Ask a DCIM administrator for access." }
            </p>
        </>
    }
}

#[cfg(test)]
mod tests {
    const CSS: &str = include_str!("../styles/app.css");

    /// Relative luminance (WCAG 2.2) of `--wren-<name>` in light and dark.
    fn luminance(name: &str) -> [f64; 2] {
        let decl = format!("--wren-{name}: light-dark(");
        let (_, rest) = CSS
            .split_once(&decl)
            .unwrap_or_else(|| panic!("no token {name}"));
        let (values, _) = rest.split_once(')').expect("closed light-dark()");
        let mut both = values.split(',').map(|hex| {
            let rgb = u32::from_str_radix(hex.trim().trim_start_matches('#'), 16).expect("hex");
            let channel = |shift: u32| {
                let c = f64::from((rgb >> shift) & 0xff) / 255.0;
                if c <= 0.04045 {
                    c / 12.92
                } else {
                    ((c + 0.055) / 1.055).powf(2.4)
                }
            };
            0.2126 * channel(16) + 0.7152 * channel(8) + 0.0722 * channel(0)
        });
        [both.next().expect("light"), both.next().expect("dark")]
    }

    fn assert_contrast(fg: &str, bg: &str, min: f64) {
        for (theme, (a, b)) in ["light", "dark"]
            .iter()
            .zip(luminance(fg).into_iter().zip(luminance(bg)))
        {
            let ratio = (a.max(b) + 0.05) / (a.min(b) + 0.05);
            assert!(ratio >= min, "{fg} on {bg} ({theme}): {ratio:.2} < {min}");
        }
    }

    #[test]
    fn contrast_in_both_themes() {
        for bg in ["page", "raised", "sunken"] {
            for fg in [
                "ink",
                "muted",
                "accent",
                "accent-hover",
                "success",
                "warning",
                "danger",
                "pending",
            ] {
                assert_contrast(fg, bg, 4.5);
            }
            assert_contrast("control", bg, 3.0);
        }
        for soft in ["accent", "success", "warning", "danger", "pending"] {
            assert_contrast("ink", &format!("{soft}-soft"), 4.5);
            assert_contrast(soft, &format!("{soft}-soft"), 4.5);
        }
        assert_contrast("on-accent", "accent", 4.5);
        assert_contrast("on-accent", "accent-hover", 4.5);
        // Fields with an error have a red border on any surface.
        for bg in ["page", "raised", "danger-soft"] {
            assert_contrast("danger", bg, 3.0);
        }
    }
}
