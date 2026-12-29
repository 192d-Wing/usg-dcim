//! One pool: its settings and the blocks it gives out space from.

use super::paging::{range_note, use_paged};
use super::parts::{none, range, show, use_form};
use super::pool_form::{PoolFields, PoolText};
use super::pools::{LimitNote, PoolState};
use crate::api::types::{Pool, PoolPatch, PoolSupernet};
use crate::api::{use_action, use_resource};
use crate::components::{
    Button, Column, Confirm, DataTable, Empty, FieldError, InputKind, Prefix, Problem, Row,
    TextField, Variant, error_for, use_announce,
};
use crate::routes::{AppLink, Route};
use crate::session::use_session;
use yew::prelude::*;
use yew_router::prelude::*;

#[derive(Properties, PartialEq)]
pub struct PoolPageProps {
    pub id: String,
}

#[component]
pub fn PoolPage(p: &PoolPageProps) -> Html {
    let me = use_session().identity;
    // Source blocks are part of what an update changes.
    let can_update = me.can_unlimited("lir:pools:update");
    let can_delete = me.can_unlimited("lir:pools:delete");
    let limited = [
        ("lir:pools:update", "change"),
        ("lir:pools:delete", "delete"),
    ]
    .into_iter()
    .find_map(|(capability, change)| me.is_limited(capability).then_some(change));
    let pool = use_resource(p.id.clone(), |api, id| async move { api.pool(&id).await });
    let deleting = use_state(|| false);
    // Raised to load the source blocks again.
    let stale_sources = use_state(|| 0_u32);
    let toggle = |open: bool| {
        let deleting = deleting.setter();
        Callback::from(move |()| deleting.set(open))
    };
    let onsaved = {
        let patch = pool.patch.clone();
        Callback::from(move |now: Pool| patch.apply(move |shown| *shown = now))
    };
    // After a refused delete the pool on screen is out of date.
    let onundeleted = {
        let (reload, stale) = (pool.reload.clone(), stale_sources.clone());
        Callback::from(move |()| {
            reload.emit(());
            stale.set(*stale + 1);
        })
    };
    // A pool that is gone needs a way out, not a retry.
    let gone = matches!(&pool.load, crate::api::Load::Failed(e) if e.is_not_found());
    let body = show(
        &pool.load,
        "Loading the pool",
        "The pool could not be loaded",
        &pool.reload,
        |shown| {
            html! {
                <>
                    <div class="mt-2 mb-6 flex flex-wrap items-start justify-between gap-4">
                        <h1 class="text-xl font-semibold">
                            <Prefix value={range(shown.min_prefix_length, shown.max_prefix_length)} large={true} />
                            <span class="mt-0.5 block wrap-anywhere">{ &shown.name }</span>
                        </h1>
                        <p class="flex items-center gap-3">
                            <span>{ format!("IPv{}", shown.ip_family) }</span>
                            <PoolState enabled={shown.enabled} />
                        </p>
                    </div>
                    if let Some(change) = limited {
                        <LimitNote {change} />
                    }
                    <div class="space-y-10">
                        <Sources pool={shown.clone()} {can_update} stale={*stale_sources} />
                        <section aria-labelledby="settings">
                            <h2 id="settings" class="mb-3 text-base font-semibold">{ "Settings" }</h2>
                            if can_update {
                                <Settings
                                    key={shown.id.clone()} pool={shown.clone()} {onsaved} onoutdated={pool.reload.clone()}
                                />
                            } else {
                                <Facts pool={shown.clone()} />
                            }
                        </section>
                        if can_delete {
                            <section aria-labelledby="delete" class="border-t border-line pt-5">
                                <h2 id="delete" class="text-base font-semibold">{ "Delete this pool" }</h2>
                                <p class="mt-1 mb-3 max-w-prose text-muted">
                                    { "Only possible if no request has ever named this pool and no block has ever come from it. To stop using a pool, turn off Enabled in its settings." }
                                </p>
                                <Button variant={Variant::Danger} onclick={toggle(true).reform(|_| ())}>{ "Delete pool" }</Button>
                            </section>
                        }
                    </div>
                    if *deleting {
                        <DeleteDialog pool={shown.clone()} onclose={toggle(false)} onoutdated={onundeleted.clone()} />
                    }
                </>
            }
        },
    );
    html! {
        <>
            <p class="mb-3">
                <AppLink to={Route::Pools} class="text-accent underline hover:text-accent-hover">{ "All pools" }</AppLink>
            </p>
            if gone {
                <h1 class="text-xl font-semibold">{ "No such pool" }</h1>
                <p class="mt-2 text-muted">{ "It may have been deleted, or the address is wrong." }</p>
            } else {
                { body }
            }
        </>
    }
}

/// The settings for users who may only read them.
#[component]
fn Facts(p: &FactsProps) -> Html {
    let p = &p.pool;
    let facts = [
        ("Short name", Some(p.slug.clone())),
        ("Description", p.description.clone()),
        ("Classification", p.classification.clone()),
        ("Default purpose", p.default_supernet_purpose.clone()),
        ("ARIN parent net handle", p.arin_parent_net_handle.clone()),
    ];
    html! {
        <dl class="grid max-w-xl grid-cols-[auto_1fr] gap-x-6 gap-y-2">
            { for facts.into_iter().map(|(name, value)| html! {
                <>
                    <dt class="text-muted">{ name }</dt>
                    <dd class="wrap-anywhere">
                        if let Some(value) = value { { value } } else { { none("Not set") } }
                    </dd>
                </>
            }) }
        </dl>
    }
}

#[derive(Properties, PartialEq)]
struct FactsProps {
    pool: Pool,
}

#[derive(Properties, PartialEq)]
struct SettingsProps {
    pool: Pool,
    onsaved: Callback<Pool>,
    onoutdated: Callback<()>,
}

#[component]
fn Settings(p: &SettingsProps) -> Html {
    let api = use_session().api;
    let form = use_form(|| PoolText::from(p.pool.clone()));
    // What the form started from. A reload may bring newer settings; fields
    // the user did not touch must not overwrite them.
    let base = use_state(|| p.pool.clone());
    let errors = use_state(Vec::new);
    let attempt = use_state(|| 0_u32);
    let action = use_action();
    let announce = use_announce();
    let onsubmit = {
        let (action, now, base) = (action.clone(), form.now.clone(), base.clone());
        let (errors, attempt) = (errors.clone(), attempt.clone());
        let (onsaved, onoutdated) = (p.onsaved.clone(), p.onoutdated.clone());
        Callback::from(move |e: SubmitEvent| {
            e.prevent_default();
            let settings = match now.check() {
                Ok(settings) => settings,
                Err(found) => {
                    errors.set(found);
                    attempt.set(*attempt + 1);
                    return;
                }
            };
            errors.set(Vec::new());
            let patch = PoolPatch::between(&base, &settings);
            if patch.is_empty() {
                announce.emit("Nothing to save: the settings are unchanged.".into());
                return;
            }
            let (api, id, announce) = (api.clone(), base.id.clone(), announce.clone());
            let base = base.setter();
            let (onsaved, onoutdated) = (onsaved.clone(), onoutdated.clone());
            action.run(
                async move { api.update_pool(&id, &patch).await },
                move |pool: Pool| {
                    announce.emit(format!("Pool {} saved.", pool.name).into());
                    base.set(pool.clone());
                    onsaved.emit(pool);
                },
                move || onoutdated.emit(()),
            );
        })
    };
    html! {
        <form novalidate={true} class="max-w-xl space-y-4" {onsubmit}>
            <PoolFields {form} errors={(*errors).clone()} attempt={*attempt} exists={true} />
            <Problem error={action.error.clone()} />
            <Button submit={true} variant={Variant::Primary} busy={action.busy}>{ "Save changes" }</Button>
        </form>
    }
}

#[derive(Properties, PartialEq)]
struct SourcesProps {
    pool: Pool,
    can_update: bool,
    /// A new number loads the list again.
    stale: u32,
}

#[component]
fn Sources(p: &SourcesProps) -> Html {
    let paged = use_paged(p.pool.id.clone(), |api, id, offset| async move {
        api.pool_supernets(&id, offset).await
    });
    let sources = &paged.list;
    use_effect_with((p.stale, sources.reload.clone()), |(stale, reload)| {
        if *stale > 0 {
            reload.emit(());
        }
    });
    let detaching = use_state(|| None::<PoolSupernet>);
    let row = |s: &PoolSupernet| {
        let mut cells = vec![
            html! { <Prefix value={s.prefix.clone()} /> },
            html! { if let Some(name) = &s.name { { name } } else { { none("No name") } } },
        ];
        if p.can_update {
            let (detaching, target) = (detaching.setter(), s.clone());
            cells.push(html! {
                <Button
                    variant={Variant::Quiet} about={s.prefix.clone()}
                    onclick={move |_| detaching.set(Some(target.clone()))}
                >
                    { "Detach" }
                </Button>
            });
        }
        Row {
            key: s.id.clone(),
            cells,
        }
    };
    let list = show(
        &sources.load,
        "Loading source blocks",
        "Source blocks could not be loaded",
        &sources.reload,
        |page| {
            if page.items.is_empty() {
                return html! {
                    <Empty title="No source blocks.">{ "The pool cannot give out anything until it has one." }</Empty>
                };
            }
            let mut columns = vec![Column::new("Address block"), Column::new("Name")];
            if p.can_update {
                columns.push(Column::quiet("Actions"));
            }
            html! {
                <DataTable
                    caption={format!("Source blocks ({})", page.total)} note={range_note(page)} heading={paged.heading.clone()} {columns}
                    rows={page.items.iter().map(row).collect::<Vec<_>>()}
                />
            }
        },
    );
    let onclose = {
        let detaching = detaching.setter();
        Callback::from(move |()| detaching.set(None))
    };
    let ondetached = {
        let (patch, reload, onclose) = (
            sources.patch.clone(),
            sources.reload.clone(),
            onclose.clone(),
        );
        Callback::from(move |id: String| {
            patch.apply(move |page| page.remove(|s| s.id == id));
            reload.emit(());
            onclose.emit(());
        })
    };
    html! {
        <section aria-label="Source blocks">
            { paged.pager("Last") }
            { list }
            { paged.end_pager() }
            if p.can_update {
                <Attach pool={p.pool.clone()} onchanged={sources.reload.clone()} />
            }
            if let Some(source) = &*detaching {
                <DetachDialog
                    pool={p.pool.clone()} source={source.clone()} {onclose} {ondetached}
                    onoutdated={sources.reload.clone()}
                />
            }
        </section>
    }
}

#[derive(Properties, PartialEq)]
struct AttachProps {
    pool: Pool,
    onchanged: Callback<()>,
}

#[component]
fn Attach(p: &AttachProps) -> Html {
    let api = use_session().api;
    let form = use_form(String::new);
    let errors = use_state(Vec::new);
    let action = use_action();
    let announce = use_announce();
    let onsubmit = {
        let (action, form, errors) = (action.clone(), form.clone(), errors.clone());
        let (pool, name, onchanged) = (p.pool.id.clone(), p.pool.name.clone(), p.onchanged.clone());
        Callback::from(move |e: SubmitEvent| {
            e.prevent_default();
            let id = form.now.trim().to_owned();
            if !crate::api::is_uuid(&id) {
                errors.set(vec![FieldError::new(
                    "attach",
                    "Paste the full id of a supernet from IPAM",
                )]);
                return;
            }
            errors.set(Vec::new());
            let (api, pool, announce) = (api.clone(), pool.clone(), announce.clone());
            let (patch, onchanged, reload) =
                (form.patch.clone(), onchanged.clone(), onchanged.clone());
            let said = format!("Source block added to {name}.");
            action.run(
                async move { api.attach_supernet(&pool, &id).await },
                move |()| {
                    patch.apply(String::clear);
                    onchanged.emit(());
                    announce.emit(said.into());
                },
                move || reload.emit(()),
            );
        })
    };
    html! {
        <form novalidate={true} class="mt-5 max-w-xl space-y-3" {onsubmit}>
            <TextField
                id="attach" label="Add a source block by supernet id" kind={InputKind::Code}
                value={form.now.clone()} error={error_for(&errors, "attach")}
                hint={format!(
                    "The id of an IPv{} supernet in IPAM. It must not belong to an organization or another pool",
                    p.pool.ip_family
                )}
                oninput={form.on(|now, v| *now = v)}
            />
            <Problem error={action.error.clone()} />
            <Button submit={true} busy={action.busy}>{ "Add source block" }</Button>
        </form>
    }
}

#[derive(Properties, PartialEq)]
struct DetachDialogProps {
    pool: Pool,
    source: PoolSupernet,
    onclose: Callback<()>,
    ondetached: Callback<String>,
    onoutdated: Callback<()>,
}

#[component]
fn DetachDialog(p: &DetachDialogProps) -> Html {
    let api = use_session().api;
    let action = use_action();
    let announce = use_announce();
    let onconfirm = {
        let (action, pool, source) = (action.clone(), p.pool.clone(), p.source.clone());
        let (ondetached, onoutdated) = (p.ondetached.clone(), p.onoutdated.clone());
        Callback::from(move |()| {
            let (api, pool, target) = (api.clone(), pool.id.clone(), source.id.clone());
            let (ondetached, onoutdated, announce) =
                (ondetached.clone(), onoutdated.clone(), announce.clone());
            let (id, said) = (source.id.clone(), format!("{} detached.", source.prefix));
            action.run(
                async move { api.detach_supernet(&pool, &target).await },
                move |()| {
                    ondetached.emit(id);
                    announce.emit(said.into());
                },
                move || onoutdated.emit(()),
            );
        })
    };
    html! {
        <Confirm
            id="detach" subject={p.source.prefix.clone()} title={format!("Detach from {}?", p.pool.name)}
            confirm="Detach block" keep="Keep block" danger={true} {action} {onconfirm} onclose={p.onclose.clone()}
        >
            <p>{ "The pool gives out no more space from this block. The block stays in IPAM. This is refused while organizations hold parts of it." }</p>
        </Confirm>
    }
}

#[derive(Properties, PartialEq)]
struct DeleteDialogProps {
    pool: Pool,
    onclose: Callback<()>,
    onoutdated: Callback<()>,
}

#[component]
fn DeleteDialog(p: &DeleteDialogProps) -> Html {
    let api = use_session().api;
    let navigator = use_navigator().expect("inside the router");
    let action = use_action();
    let announce = use_announce();
    let onconfirm = {
        let (action, pool, onoutdated) = (action.clone(), p.pool.clone(), p.onoutdated.clone());
        Callback::from(move |()| {
            let (api, id, onoutdated) = (api.clone(), pool.id.clone(), onoutdated.clone());
            let (navigator, announce) = (navigator.clone(), announce.clone());
            let said = format!("Pool {} deleted.", pool.name);
            action.run(
                async move { api.delete_pool(&id).await },
                move |()| {
                    // Replaces the page of the deleted pool in the history.
                    navigator.replace(&Route::Pools);
                    announce.emit(said.into());
                },
                move || onoutdated.emit(()),
            );
        })
    };
    html! {
        <Confirm
            id="delete-pool" subject={range(p.pool.min_prefix_length, p.pool.max_prefix_length)}
            title={format!("Delete pool {}?", p.pool.name)} confirm="Delete pool" keep="Keep pool"
            danger={true} {action} {onconfirm} onclose={p.onclose.clone()}
        >
            <p>
                { "The pool is deleted for good and its source blocks are detached. They stay in IPAM. This is refused if any request has ever named the pool, even one that was cancelled or rejected, or if any block has ever come from it." }
            </p>
        </Confirm>
    }
}
