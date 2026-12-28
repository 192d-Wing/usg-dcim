//! Loading, empty and failed.

use super::Button;
use crate::api::ApiError;
use yew::prelude::*;

/// Quick answers should not flash a skeleton.
const LOADING_DELAY_MS: u32 = 250;

#[derive(Properties, PartialEq)]
pub struct LoadingProps {
    /// What is loading: "Loading requests".
    pub label: AttrValue,
}

/// Skeleton lines, after a short delay.
#[component]
pub fn Loading(p: &LoadingProps) -> Html {
    let shown = use_state(|| false);
    {
        let shown = shown.setter();
        use_effect_with((), move |()| {
            let timer =
                gloo_timers::callback::Timeout::new(LOADING_DELAY_MS, move || shown.set(true));
            // Dropping the timer cancels it.
            move || drop(timer)
        });
    }
    html! {
        <div role="status">
            if *shown {
                <p class="text-muted">{ &p.label }</p>
                <div aria-hidden="true" class="mt-4 max-w-2xl animate-pulse space-y-3">
                    <div class="h-4 w-2/5 rounded-sm bg-line"></div>
                    <div class="h-4 w-4/5 rounded-sm bg-line"></div>
                    <div class="h-4 w-3/5 rounded-sm bg-line"></div>
                </div>
            }
        </div>
    }
}

#[derive(Properties, PartialEq)]
pub struct EmptyProps {
    /// "No requests yet."
    pub title: AttrValue,
    /// What to do next: a sentence, a link or a button.
    #[prop_or_default]
    pub children: Html,
}

#[component]
pub fn Empty(p: &EmptyProps) -> Html {
    html! {
        <div class="border-l-4 border-line px-4 py-3">
            <p class="font-semibold">{ &p.title }</p>
            <div class="mt-1 text-muted empty:hidden">{ p.children.clone() }</div>
        </div>
    }
}

#[derive(Properties, PartialEq)]
pub struct ErrorStateProps {
    /// What failed: "Requests could not be loaded".
    pub title: AttrValue,
    pub error: ApiError,
    /// Offered only when trying again can help.
    #[prop_or_default]
    pub onretry: Option<Callback<()>>,
}

/// Stands in for content that could not be loaded.
#[component]
pub fn ErrorState(p: &ErrorStateProps) -> Html {
    let retry = p.onretry.clone().filter(|_| p.error.can_retry());
    html! {
        <div role="alert" class="border-l-4 border-danger px-4 py-3">
            <p class="font-semibold">{ &p.title }</p>
            <p class="mt-1 max-w-prose wrap-anywhere">{ p.error.to_string() }</p>
            if let Some(retry) = retry {
                <p class="mt-3">
                    <Button onclick={move |_| retry.emit(())}>{ "Try again" }</Button>
                </p>
            }
        </div>
    }
}

#[derive(Properties, PartialEq)]
pub struct ProblemProps {
    pub error: Option<ApiError>,
}

/// Why an action failed, next to the button that started it. Pass `None`
/// while there is no error. A lost or uncertain write looks different from a
/// refusal, because the user must check before trying again.
#[component]
pub fn Problem(p: &ProblemProps) -> Html {
    let look = match &p.error {
        Some(ApiError::Unconfirmed | ApiError::SessionRenewed) => "border-warning bg-warning-soft",
        _ => "border-danger bg-danger-soft",
    };
    html! {
        <div role="alert">
            if let Some(error) = &p.error {
                <p class={classes!("rounded", "border", "px-3", "py-2", "text-ink", "wrap-anywhere", look)}>
                    { error.to_string() }
                </p>
            }
        </div>
    }
}
