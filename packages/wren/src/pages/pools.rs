//! Pools: what the registry gives blocks from.

use super::parts::{PageHead, none, range, show, use_form};
use super::pool_form::{PoolFields, PoolText};
use crate::api::types::Pool;
use crate::api::{use_action, use_resource};
use crate::components::{
    Badge, Button, Column, Confirm, DataTable, Empty, Row, Tone, Variant, use_announce,
};
use crate::routes::{AppLink, Route};
use crate::session::use_session;
use yew::prelude::*;
use yew_router::prelude::*;

#[component]
pub fn Pools() -> Html {
    let me = use_session().identity;
    let can_create = me.can_unlimited("lir:pools:create");
    let pools = use_resource((), |api, ()| async move { api.pools().await });
    let creating = use_state(|| false);

    let row = |p: &Pool| Row {
        key: p.id.clone(),
        cells: vec![
            html! {
                <>
                    <span class="prefix block">{ range(p.min_prefix_length, p.max_prefix_length) }</span>
                    <AppLink
                        to={Route::Pool { id: p.id.clone() }}
                        class="font-semibold wrap-anywhere text-accent underline hover:text-accent-hover"
                    >
                        { &p.name }
                    </AppLink>
                </>
            },
            html! { format!("IPv{}", p.ip_family) },
            html! { <PoolState enabled={p.enabled} /> },
            html! { <span class="font-mono text-xs wrap-anywhere">{ &p.slug }</span> },
            html! {
                if let Some(handle) = &p.arin_parent_net_handle {
                    <span class="font-mono text-xs wrap-anywhere">{ handle }</span>
                } else {
                    { "Internal, not registered" }
                }
            },
            html! {
                if let Some(text) = &p.description { <span class="wrap-anywhere">{ text }</span> } else { { none("No description") } }
            },
        ],
    };
    let list = show(
        &pools.load,
        "Loading pools",
        "Pools could not be loaded",
        &pools.reload,
        |page| {
            if page.items.is_empty() {
                return html! {
                    <Empty title="No pools yet.">
                        { if can_create { "Create one to start approving requests." } else { "The registry has not set one up." } }
                    </Empty>
                };
            }
            html! {
                <DataTable
                    caption={format!("Pools ({})", page.total)}
                    note={page.cut_off()}
                    columns={vec![
                        Column::new("Pool"), Column::new("IP version"), Column::new("State"),
                        Column::new("Short name"), Column::new("ARIN parent"), Column::new("Description"),
                    ]}
                    rows={page.items.iter().map(row).collect::<Vec<_>>()}
                />
            }
        },
    );
    let toggle = |open: bool| {
        let creating = creating.setter();
        Callback::from(move |()| creating.set(open))
    };
    html! {
        <>
            <PageHead
                title="Pools" lead="Each pool gives out blocks of certain sizes from its source blocks."
                onrefresh={pools.reload.clone()} refreshing={pools.loading}
            >
                if can_create {
                    <Button variant={Variant::Primary} onclick={toggle(true).reform(|_| ())}>{ "New pool" }</Button>
                }
            </PageHead>
            if me.is_limited("lir:pools:create") {
                <LimitNote change="change" />
            }
            { list }
            if *creating {
                <CreateDialog onclose={toggle(false)} onoutdated={pools.reload.clone()} />
            }
        </>
    }
}

/// Why a user who holds a capability for pool changes does not see them.
/// Pools are shared by all organizations.
#[component]
pub fn LimitNote(p: &LimitNoteProps) -> Html {
    html! {
        <p class="mb-5 max-w-prose text-muted">
            { format!("Only administrators without a scope limit can {} pools.", p.change) }
        </p>
    }
}

#[derive(Properties, PartialEq)]
pub struct LimitNoteProps {
    /// "change", or the one change that is meant: "delete".
    pub change: &'static str,
}

#[derive(Properties, PartialEq)]
pub struct PoolStateProps {
    pub enabled: bool,
}

#[component]
pub fn PoolState(p: &PoolStateProps) -> Html {
    if p.enabled {
        html! { <Badge tone={Tone::Success} label="Enabled" /> }
    } else {
        html! { <Badge tone={Tone::Neutral} label="Disabled" /> }
    }
}

#[derive(Properties, PartialEq)]
struct CreateDialogProps {
    onclose: Callback<()>,
    onoutdated: Callback<()>,
}

#[component]
fn CreateDialog(p: &CreateDialogProps) -> Html {
    let api = use_session().api;
    let navigator = use_navigator().expect("inside the router");
    let form = use_form(PoolText::default);
    let errors = use_state(Vec::new);
    let attempt = use_state(|| 0_u32);
    let action = use_action();
    let announce = use_announce();
    let onconfirm = {
        let (action, now) = (action.clone(), form.now.clone());
        let (errors, attempt) = (errors.clone(), attempt.clone());
        let onoutdated = p.onoutdated.clone();
        Callback::from(move |()| {
            let settings = match now.check() {
                Ok(settings) => settings,
                Err(found) => {
                    errors.set(found);
                    attempt.set(*attempt + 1);
                    return;
                }
            };
            errors.set(Vec::new());
            let (api, announce, navigator) = (api.clone(), announce.clone(), navigator.clone());
            let onoutdated = onoutdated.clone();
            action.run(
                async move { api.create_pool(&settings).await },
                move |pool: Pool| {
                    // On to its page: it cannot give out anything before it
                    // has a source block.
                    navigator.push(&Route::Pool { id: pool.id });
                    announce.emit(
                        format!("Pool {} created. Add a source block next.", pool.name).into(),
                    );
                },
                move || onoutdated.emit(()),
            );
        })
    };
    html! {
        <Confirm
            id="new-pool" title="New pool" confirm="Create pool" keep="Cancel" {action} {onconfirm}
            onclose={p.onclose.clone()}
        >
            <PoolFields {form} errors={(*errors).clone()} attempt={*attempt} />
        </Confirm>
    }
}
