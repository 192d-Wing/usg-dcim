//! Request space: the form a tenant fills in.

use super::parts::{
    PageHead, choices_hint, lookup_hint, parse_length, range, text, use_form, wanted_size,
};
use super::use_pending;
use crate::api::types::NewRequest;
use crate::api::{ApiError, Load, use_action, use_resource};
use crate::components::{
    Button, Choice, Empty, ErrorSummary, FieldError, InputKind, Problem, SelectField, TextArea,
    TextField, Variant, error_for, use_announce,
};
use crate::session::use_session;
use std::cell::RefCell;
use yew::prelude::*;

#[derive(Clone, Debug, PartialEq)]
struct Draft {
    organization: String,
    ip_family: i16,
    length: String,
    pool: String,
    purpose: String,
    justification: String,
}

impl Default for Draft {
    fn default() -> Self {
        Self {
            organization: String::new(),
            ip_family: 4,
            length: "28".into(),
            pool: String::new(),
            purpose: String::new(),
            justification: String::new(),
        }
    }
}

impl Draft {
    fn check(&self) -> Result<NewRequest, Vec<FieldError>> {
        let mut errors = Vec::new();
        if self.organization.is_empty() {
            errors.push(FieldError::new("organization", "Choose an organization"));
        }
        let prefix_length = parse_length(&self.length, self.ip_family).unwrap_or_else(|e| {
            errors.push(FieldError::new("length", e));
            0
        });
        let justification = text(&self.justification).unwrap_or_else(|| {
            errors.push(FieldError::new(
                "justification",
                "Say why you need this space",
            ));
            String::new()
        });
        if !errors.is_empty() {
            return Err(errors);
        }
        Ok(NewRequest {
            organization_id: self.organization.clone(),
            ip_family: self.ip_family,
            prefix_length,
            justification,
            pool_id: text(&self.pool),
            purpose: text(&self.purpose),
        })
    }
}

thread_local! {
    /// What the user typed, with their id, so that it outlives this screen
    /// (another screen, or an embedded session that ended). Memory only: it
    /// is gone with the page, and never shown to another user.
    static KEPT: RefCell<Option<(String, Draft)>> = const { RefCell::new(None) };
}

fn kept(user: Option<&str>) -> Option<Draft> {
    KEPT.with_borrow(|kept| {
        kept.as_ref()
            .filter(|(owner, _)| Some(owner.as_str()) == user)
            .map(|(_, draft)| draft.clone())
    })
}

#[component]
pub fn RequestSpace() -> Html {
    let session = use_session();
    let user = session.identity.id.clone();
    let is_limited = session.identity.is_limited("lir:requests:create");
    let form = use_form(|| kept(user.as_deref()).unwrap_or_default());
    let draft = &form.now;
    let errors = use_state(Vec::new);
    let attempt = use_state(|| 0_u32);
    let action = use_action();
    let announce = use_announce();
    let pending = use_pending();
    let organizations = use_resource((), |api, ()| async move { api.organizations().await }).load;
    let pools = use_resource((), |api, ()| async move { api.pools().await }).load;

    use_effect_with(draft.clone(), move |draft| {
        KEPT.set(user.map(|user| (user, draft.clone())));
    });
    let onsubmit = {
        let (draft, patch) = (draft.clone(), form.patch.clone());
        let (errors, attempt, action) = (errors.clone(), attempt.clone(), action.clone());
        Callback::from(move |e: SubmitEvent| {
            e.prevent_default();
            let request = match draft.check() {
                Ok(request) => request,
                Err(found) => {
                    errors.set(found);
                    attempt.set(*attempt + 1);
                    return;
                }
            };
            errors.set(Vec::new());
            let done = {
                let (sent, patch, announce) = (draft.clone(), patch.clone(), announce.clone());
                let pending = pending.update.clone();
                move |_| {
                    patch.apply(move |now| {
                        // The rest stays, for the next block of the same kind.
                        if now.purpose == sent.purpose {
                            now.purpose.clear();
                        }
                        if now.justification == sent.justification {
                            now.justification.clear();
                        }
                    });
                    announce.emit("Request sent. You can follow it under My requests.".into());
                    pending.emit(None);
                }
            };
            let api = session.api.clone();
            action.run(
                async move { api.submit_request(&request).await },
                done,
                || (),
            );
        })
    };

    let (block, size) = match parse_length(&draft.length, draft.ip_family) {
        Ok(length) => (format!("/{length}"), wanted_size(draft.ip_family, length)),
        Err(_) => ("/…".to_owned(), "Enter a prefix length below".to_owned()),
    };
    let example = if draft.ip_family == 4 {
        "For example 28"
    } else {
        "For example 64, one subnet"
    };
    let (organization_choices, organization_hint) = match &organizations {
        Load::Ready(page) => (
            page.items
                .iter()
                .map(|o| Choice::new(o.id.clone(), o.name.clone()))
                .collect(),
            choices_hint(page, "The block will belong to it"),
        ),
        Load::Loading => (Vec::new(), "Loading organizations".into()),
        Load::Failed(e) => (Vec::new(), lookup_hint("Organizations", e)),
    };
    let mut pool_choices = Vec::new();
    let pool_hint = match &pools {
        Load::Ready(page) => {
            pool_choices.extend(
                page.items
                    .iter()
                    .filter(|p| p.enabled && p.ip_family == draft.ip_family)
                    .map(|p| {
                        let lengths = range(p.min_prefix_length, p.max_prefix_length);
                        Choice::new(p.id.clone(), format!("{} ({lengths})", p.name))
                    }),
            );
            // A native list has no second line, so the text goes here.
            let chosen = page.items.iter().find(|p| p.id == draft.pool);
            choices_hint(
                page,
                chosen
                    .and_then(|p| p.description.as_deref())
                    .unwrap_or("The registry may use a different pool"),
            )
        }
        Load::Loading => "Loading pools".into(),
        Load::Failed(ApiError::MissingCapability(_)) => {
            "Your account cannot list pools. The registry picks one".into()
        }
        Load::Failed(e) => lookup_hint("Pools", e),
    };
    let head = html! {
        <PageHead
            title="Request space"
            lead="Ask the registry for an address block. You get a decision under My requests."
        />
    };
    // Every request is for an organization, so without one there is no form.
    if matches!(&organizations, Load::Ready(page) if page.items.is_empty()) {
        return html! {
            <>
                { head }
                if is_limited {
                    <Empty title="Your account is not assigned to an organization.">
                        { "You can request space only for your own organizations. Ask an administrator to assign you to one." }
                    </Empty>
                } else {
                    <Empty title="No organizations yet.">
                        { "Space is requested for an organization. An administrator must add one first." }
                    </Empty>
                }
            </>
        };
    }
    html! {
        <>
            { head }
            <form novalidate={true} {onsubmit} class="max-w-xl space-y-5">
                <ErrorSummary errors={(*errors).clone()} attempt={*attempt} />
                <div class="border-l-4 border-accent py-1 pl-4">
                    <p class="prefix text-3xl text-accent">{ block }</p>
                    <p id="size" class="text-muted">{ size }</p>
                </div>
                <SelectField
                    id="organization" label="Organization" none="Choose an organization"
                    value={draft.organization.clone()} choices={organization_choices}
                    hint={organization_hint} error={error_for(&errors, "organization")}
                    onchange={form.on(|d: &mut Draft, v: String| d.organization = v)}
                />
                <SelectField
                    id="family" label="IP version" value={draft.ip_family.to_string()}
                    choices={vec![Choice::new("4", "IPv4"), Choice::new("6", "IPv6")]}
                    // Pools serve one version, so the choice below no longer fits.
                    onchange={form.on(|d: &mut Draft, v: String| {
                        d.ip_family = if v == "6" { 6 } else { 4 };
                        d.pool.clear();
                    })}
                />
                <TextField
                    id="length" label="Prefix length" kind={InputKind::Number} value={draft.length.clone()}
                    hint={example} error={error_for(&errors, "length")}
                    oninput={form.on(|d: &mut Draft, v: String| d.length = v)}
                />
                <SelectField
                    id="pool" label="Preferred pool" optional={true} none="No preference, the registry picks"
                    value={draft.pool.clone()} choices={pool_choices} hint={Some(pool_hint)}
                    onchange={form.on(|d: &mut Draft, v: String| d.pool = v)}
                />
                <TextField
                    id="purpose" label="Purpose" maxlength={32} optional={true} value={draft.purpose.clone()}
                    hint="One word, such as mgmt, data or storage"
                    oninput={form.on(|d: &mut Draft, v: String| d.purpose = v)}
                />
                <TextArea
                    id="justification" label="Why you need it" rows={4} value={draft.justification.clone()}
                    hint="The registry decides on this" error={error_for(&errors, "justification")}
                    oninput={form.on(|d: &mut Draft, v: String| d.justification = v)}
                />
                <Problem error={action.error.clone()} />
                <Button submit={true} variant={Variant::Primary} busy={action.busy}>{ "Send request" }</Button>
            </form>
        </>
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn filled() -> Draft {
        Draft {
            organization: "o1".into(),
            justification: " Lab \n".into(),
            ..Draft::default()
        }
    }

    #[test]
    fn defaults_are_a_v4_28() {
        let request = filled().check().expect("valid");
        assert_eq!((request.ip_family, request.prefix_length), (4, 28));
        assert_eq!(request.justification, "Lab");
        assert_eq!((request.pool_id, request.purpose), (None, None));
    }

    #[test]
    fn empty_fields_are_named_in_order() {
        let draft = Draft {
            length: "33".into(),
            justification: " ".into(),
            ..Draft::default()
        };
        let fields: Vec<_> = draft.check().unwrap_err().iter().map(|e| e.field).collect();
        assert_eq!(fields, ["organization", "length", "justification"]);
    }

    #[test]
    fn a_kept_draft_is_for_its_owner_only() {
        KEPT.set(Some(("u1".into(), filled())));
        assert_eq!(kept(Some("u1")), Some(filled()));
        assert_eq!(kept(Some("u2")), None);
        assert_eq!(kept(None), None);
    }
}
