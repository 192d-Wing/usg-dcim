//! How many requests wait for a decision, for the navigation.

use crate::routes::Route;
use crate::session::use_session;
use yew::prelude::*;
use yew_router::prelude::use_route;

/// Shared by the navigation and the screens that change the number.
#[derive(Clone, PartialEq)]
pub struct PendingCount {
    /// `None` while unknown, and for users who do not decide requests: a
    /// scope limit rules that out, and nothing waits for them.
    pub count: Option<i64>,
    /// `Some` sets the number, `None` asks the server again.
    pub update: Callback<Option<i64>>,
}

#[hook]
pub fn use_pending() -> PendingCount {
    use_context().expect("inside PendingProvider")
}

#[component]
pub fn PendingProvider(p: &yew::html::ChildrenProps) -> Html {
    let session = use_session();
    let shown = Route::Approvals.permitted(|c| session.identity.can_unlimited(c))
        && session.can("lir:requests:read");
    let count = use_state(|| None::<i64>);
    let update = {
        let count = count.setter();
        use_callback(shown, move |number: Option<i64>, shown| {
            if !shown {
                return;
            }
            if number.is_some() {
                count.set(number);
                return;
            }
            let (api, count) = (session.api.clone(), count.clone());
            yew::platform::spawn_local(async move {
                // Without an answer the navigation shows no number; the
                // Approvals screen says what is wrong.
                count.set(api.pending_count().await.ok());
            });
        })
    };
    // Approvals learns the number from its own list, and "/" leads there.
    let route = use_route::<Route>();
    let from_list = matches!(route, Some(Route::Home | Route::Approvals));
    use_effect_with((update.clone(), from_list), {
        let unknown = count.is_none();
        move |(update, from_list)| {
            if unknown && !from_list {
                update.emit(None);
            }
        }
    });
    let context = PendingCount {
        count: *count,
        update,
    };
    html! {
        <ContextProvider<PendingCount> {context}>
            { p.children.clone() }
        </ContextProvider<PendingCount>>
    }
}
