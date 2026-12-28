//! Unassigned: allocations to move from the LIR landing fabric to the fabric
//! where they will be used.

use super::paging::{range_note, use_paged};
use super::parts::{PageHead, choices_hint, lookup_hint, show, use_names};
use crate::api::types::{Allocation, AllocationStatus, Page, Vrf};
use crate::api::{Load, use_action, use_resource};
use crate::components::{
    ArinState, Button, Choice, Column, Confirm, DataTable, Empty, ErrorSummary, FieldError, Prefix,
    Row, SelectField, Variant, When, error_for, use_announce,
};
use crate::session::use_session;
use yew::prelude::*;

#[component]
pub fn Unassigned() -> Html {
    let can_move = use_session().can("ipam:supernets:update");
    let paged = use_paged((), |api, (), offset| async move {
        api.allocations(Some(AllocationStatus::Active), offset)
            .await
    });
    let allocations = &paged.list;
    let names = use_names();
    let moving = use_state(|| None::<Allocation>);

    let row = |a: &Allocation| {
        let mut cells = vec![
            html! { <Prefix value={a.prefix.clone()} /> },
            html! { names.get(&a.organization_id) },
            html! { <When at={a.allocated_at.clone()} /> },
            html! { <ArinState status={a.arin_status.clone()} /> },
        ];
        if can_move {
            let (moving, target) = (moving.setter(), a.clone());
            cells.push(html! {
                <Button
                    variant={Variant::Quiet} about={a.prefix.clone()}
                    onclick={move |_| moving.set(Some(target.clone()))}
                >
                    { "Move" }
                </Button>
            });
        }
        Row {
            key: a.id.clone(),
            cells,
        }
    };
    let list = show(
        &allocations.load,
        "Loading allocations",
        "Allocations could not be loaded",
        &allocations.reload,
        |page| {
            if page.items.is_empty() {
                return html! {
                    <Empty title="No active allocations.">{ "A block appears here when the registry approves a request." }</Empty>
                };
            }
            let mut columns = vec![
                Column::new("Address block"),
                Column::new("Organization"),
                Column::new("Allocated"),
                Column::new("ARIN"),
            ];
            if can_move {
                columns.push(Column::quiet("Actions"));
            }
            html! {
                <DataTable
                    caption={format!("Active allocations ({})", page.total)} note={range_note(page)} heading={paged.heading.clone()} {columns}
                    rows={page.items.iter().map(row).collect::<Vec<_>>()}
                />
            }
        },
    );
    let onclose = {
        let moving = moving.setter();
        Callback::from(move |()| moving.set(None))
    };
    html! {
        <>
            <PageHead
                title="Unassigned"
                lead="Move each block to the fabric and VRF where you will use it. Blocks that were already moved stay in this list until they are returned."
                onrefresh={allocations.reload.clone()} refreshing={allocations.loading}
            />
            { paged.pager("Last") }
            { list }
            { paged.end_pager() }
            if let Some(allocation) = &*moving {
                <MoveDialog allocation={allocation.clone()} {onclose} onchanged={allocations.reload.clone()} />
            }
        </>
    }
}

/// The default VRF first, then by name.
fn sorted(page: &Page<Vrf>) -> Vec<Choice> {
    let mut vrfs: Vec<&Vrf> = page.items.iter().collect();
    vrfs.sort_by_key(|v| (!v.is_default, v.name.to_lowercase()));
    vrfs.into_iter()
        .map(|v| {
            let default = if v.is_default { " (default)" } else { "" };
            Choice::new(v.id.clone(), format!("{}{default}", v.name))
        })
        .collect()
}

#[derive(Properties, PartialEq)]
struct MoveDialogProps {
    allocation: Allocation,
    onclose: Callback<()>,
    onchanged: Callback<()>,
}

#[component]
fn MoveDialog(p: &MoveDialogProps) -> Html {
    let api = use_session().api;
    let fabric = use_state(String::new);
    let vrf = use_state(String::new);
    let errors = use_state(Vec::new);
    let attempt = use_state(|| 0_u32);
    let action = use_action();
    let announce = use_announce();
    let fabrics = use_resource((), |api, ()| async move { api.fabrics().await }).load;
    let vrfs = use_resource((*fabric).clone(), |api, fabric| async move {
        if fabric.is_empty() {
            return Ok(None);
        }
        api.vrfs(&fabric).await.map(Some)
    })
    .load;

    let (fabric_choices, fabric_hint): (Vec<Choice>, AttrValue) = match &fabrics {
        // Blocks cannot be moved into the fabric they come from.
        Load::Ready(page) => (
            page.items
                .iter()
                .filter(|f| !f.is_system)
                .map(|f| Choice::new(f.id.clone(), format!("{} ({})", f.name, f.slug)))
                .collect(),
            choices_hint(page, "Fabrics that the system manages are left out"),
        ),
        Load::Loading => (Vec::new(), "Loading fabrics".into()),
        Load::Failed(e) => (Vec::new(), lookup_hint("Fabrics", e)),
    };
    let (vrf_choices, vrf_hint): (Vec<Choice>, AttrValue) = match &vrfs {
        Load::Ready(None) => (Vec::new(), "Choose a fabric first".into()),
        Load::Ready(Some(page)) if page.items.is_empty() => (
            Vec::new(),
            "This fabric has no VRF. Choose another fabric".into(),
        ),
        Load::Ready(Some(page)) => (
            sorted(page),
            choices_hint(page, "VRFs of the chosen fabric"),
        ),
        Load::Loading => (Vec::new(), "Loading VRFs".into()),
        Load::Failed(e) => (Vec::new(), lookup_hint("VRFs", e)),
    };
    let onconfirm = {
        let (action, fabric, vrf) = (action.clone(), fabric.clone(), vrf.clone());
        let (errors, attempt) = (errors.clone(), attempt.clone());
        let (allocation, choices) = (p.allocation.clone(), fabric_choices.clone());
        let (onclose, onchanged) = (p.onclose.clone(), p.onchanged.clone());
        Callback::from(move |()| {
            let mut found = Vec::new();
            if fabric.is_empty() {
                found.push(FieldError::new("move-fabric", "Choose a fabric"));
            }
            if vrf.is_empty() {
                found.push(FieldError::new("move-vrf", "Choose a VRF"));
            }
            let wrong = !found.is_empty();
            errors.set(found);
            if wrong {
                attempt.set(*attempt + 1);
                return;
            }
            let to = choices
                .iter()
                .find(|c| c.value == *fabric)
                .map_or_else(|| "the fabric".into(), |c| c.label.clone());
            let said = format!("{} moved to {to}.", allocation.prefix);
            let (api, supernet) = (api.clone(), allocation.tenant_supernet_id.clone());
            let (fabric, vrf) = ((*fabric).clone(), (*vrf).clone());
            let (onclose, onchanged, reload) =
                (onclose.clone(), onchanged.clone(), onchanged.clone());
            let announce = announce.clone();
            action.run(
                async move { api.move_supernet(&supernet, &fabric, &vrf).await },
                move |_| {
                    onclose.emit(());
                    onchanged.emit(());
                    announce.emit(said.into());
                },
                move || reload.emit(()),
            );
        })
    };
    let onfabric = {
        let (fabric, vrf) = (fabric.setter(), vrf.setter());
        Callback::from(move |v| {
            fabric.set(v);
            // It belongs to the old fabric.
            vrf.set(String::new());
        })
    };
    let onvrf = {
        let vrf = vrf.setter();
        Callback::from(move |v| vrf.set(v))
    };
    html! {
        <Confirm
            id="move" subject={p.allocation.prefix.clone()} title="Move this block" confirm="Move block"
            keep="Cancel" {action} {onconfirm} onclose={p.onclose.clone()}
        >
            <p>{ "The block leaves the LIR landing fabric. You can do this once: it cannot be moved back or moved again here." }</p>
            <ErrorSummary errors={(*errors).clone()} attempt={*attempt} />
            <SelectField
                id="move-fabric" label="Fabric" none="Choose a fabric" value={(*fabric).clone()}
                choices={fabric_choices} hint={fabric_hint} error={error_for(&errors, "move-fabric")}
                onchange={onfabric}
            />
            <SelectField
                id="move-vrf" label="VRF" none="Choose a VRF" value={(*vrf).clone()}
                disabled={vrf_choices.is_empty()} choices={vrf_choices} hint={vrf_hint}
                error={error_for(&errors, "move-vrf")} onchange={onvrf}
            />
        </Confirm>
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_default_vrf_comes_first() {
        let vrf = |name: &str, is_default| Vrf {
            id: name.into(),
            fabric_id: "f".into(),
            name: name.into(),
            is_default,
        };
        let page = Page {
            items: vec![vrf("beta", false), vrf("Alpha", false), vrf("main", true)],
            total: 3,
            limit: 200,
            offset: 0,
        };
        let labels: Vec<_> = sorted(&page).iter().map(|c| c.label.to_string()).collect();
        assert_eq!(labels, ["main (default)", "Alpha", "beta"]);
    }
}
