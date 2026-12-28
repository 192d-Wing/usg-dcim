//! The fields of a pool, for creating and for changing one.

use super::parts::{Form, choices_hint, lookup_hint, parse_length, text};
use crate::api::types::{Pool, PoolSettings};
use crate::api::{Load, use_resource};
use crate::components::{
    CheckboxField, Choice, ErrorSummary, FieldError, InputKind, SelectField, TextArea, TextField,
    error_for,
};
use yew::prelude::*;

#[derive(Clone, Debug, PartialEq)]
pub struct PoolText {
    pub name: String,
    pub slug: String,
    pub description: String,
    pub ip_family: i16,
    pub fabric: String,
    pub classification: String,
    pub min: String,
    pub max: String,
    pub purpose: String,
    pub arin: String,
    pub enabled: bool,
}

impl Default for PoolText {
    fn default() -> Self {
        Self {
            name: String::new(),
            slug: String::new(),
            description: String::new(),
            ip_family: 4,
            fabric: String::new(),
            classification: String::new(),
            min: "24".into(),
            max: "29".into(),
            purpose: String::new(),
            arin: String::new(),
            enabled: true,
        }
    }
}

impl From<Pool> for PoolText {
    fn from(p: Pool) -> Self {
        Self {
            name: p.name,
            slug: p.slug,
            description: p.description.unwrap_or_default(),
            ip_family: p.ip_family,
            fabric: p.fabric_id.unwrap_or_default(),
            classification: p.classification.unwrap_or_default(),
            min: p.min_prefix_length.to_string(),
            max: p.max_prefix_length.to_string(),
            purpose: p.default_supernet_purpose.unwrap_or_default(),
            arin: p.arin_parent_net_handle.unwrap_or_default(),
            enabled: p.enabled,
        }
    }
}

impl PoolText {
    pub fn check(&self) -> Result<PoolSettings, Vec<FieldError>> {
        let mut errors = Vec::new();
        let mut required = |field, value: &str, message: &'static str| {
            text(value).unwrap_or_else(|| {
                errors.push(FieldError::new(field, message));
                String::new()
            })
        };
        let name = required("pool-name", &self.name, "Enter a name");
        let slug = required("pool-slug", &self.slug, "Enter a short name");
        let min = parse_length(&self.min, self.ip_family)
            .map_err(|e| errors.push(FieldError::new("pool-min", e)));
        let max = parse_length(&self.max, self.ip_family)
            .map_err(|e| errors.push(FieldError::new("pool-max", e)));
        if let (Ok(min), Ok(max)) = (min, max)
            && min > max
        {
            errors.push(FieldError::new(
                "pool-max",
                "Enter a length that is not shorter than the largest block's",
            ));
        }
        let (Ok(min), Ok(max), true) = (min, max, errors.is_empty()) else {
            return Err(errors);
        };
        Ok(PoolSettings {
            name,
            slug,
            description: text(&self.description),
            ip_family: self.ip_family,
            fabric_id: text(&self.fabric),
            classification: text(&self.classification),
            min_prefix_length: min,
            max_prefix_length: max,
            default_supernet_purpose: text(&self.purpose),
            arin_parent_net_handle: text(&self.arin),
            enabled: self.enabled,
        })
    }
}

#[derive(Properties, PartialEq)]
pub struct PoolFieldsProps {
    pub form: Form<PoolText>,
    pub errors: Vec<FieldError>,
    pub attempt: u32,
    /// The IP version is fixed once the pool exists.
    #[prop_or_default]
    pub exists: bool,
}

#[component]
pub fn PoolFields(p: &PoolFieldsProps) -> Html {
    let fabrics = use_resource((), |api, ()| async move { api.fabrics().await }).load;
    let (form, now, errors) = (&p.form, &p.form.now, &p.errors);
    let mut choices: Vec<Choice> = Vec::new();
    let fabric_hint: AttrValue = match &fabrics {
        Load::Ready(page) => {
            choices.extend(
                page.items
                    .iter()
                    .map(|f| Choice::new(f.id.clone(), format!("{} ({})", f.name, f.slug))),
            );
            choices_hint(page, "For information: where the source blocks are used")
        }
        Load::Loading => "Loading fabrics".into(),
        Load::Failed(e) => lookup_hint("Fabrics", e),
    };
    if !now.fabric.is_empty() && !choices.iter().any(|c| c.value == now.fabric) {
        choices.insert(0, Choice::new(now.fabric.clone(), "Current fabric"));
    }
    html! {
        <>
            <ErrorSummary errors={errors.clone()} attempt={p.attempt} />
            <TextField
                id="pool-name" label="Name" maxlength={128} value={now.name.clone()} error={error_for(errors, "pool-name")}
                oninput={form.on(|f, v| f.name = v)}
            />
            <TextField
                id="pool-slug" label="Short name" maxlength={64} kind={InputKind::Code} value={now.slug.clone()}
                hint="For addresses and scripts: small letters, digits and hyphens"
                error={error_for(errors, "pool-slug")} oninput={form.on(|f, v| f.slug = v)}
            />
            <TextArea
                id="pool-description" label="Description" maxlength={512} optional={true} rows={2}
                value={now.description.clone()} oninput={form.on(|f, v| f.description = v)}
            />
            <SelectField
                id="pool-family" label="IP version" value={now.ip_family.to_string()}
                choices={vec![Choice::new("4", "IPv4"), Choice::new("6", "IPv6")]}
                disabled={p.exists} hint={p.exists.then_some("Cannot be changed after the pool is created")}
                onchange={form.on(|f, v: String| f.ip_family = if v == "6" { 6 } else { 4 })}
            />
            <div class="flex flex-wrap gap-x-8 gap-y-4">
                <TextField
                    id="pool-min" label="Largest block" kind={InputKind::Number} value={now.min.clone()}
                    hint="Shortest prefix length, such as 24" error={error_for(errors, "pool-min")}
                    oninput={form.on(|f, v| f.min = v)}
                />
                <TextField
                    id="pool-max" label="Smallest block" kind={InputKind::Number} value={now.max.clone()}
                    hint="Longest prefix length, such as 29" error={error_for(errors, "pool-max")}
                    oninput={form.on(|f, v| f.max = v)}
                />
            </div>
            <SelectField
                id="pool-fabric" label="Fabric" optional={true} none="None" value={now.fabric.clone()}
                {choices} hint={fabric_hint} onchange={form.on(|f, v| f.fabric = v)}
            />
            <TextField
                id="pool-classification" label="Classification" maxlength={32} optional={true}
                value={now.classification.clone()} hint="For example NIPR or SIPR"
                oninput={form.on(|f, v| f.classification = v)}
            />
            <TextField
                id="pool-purpose" label="Default purpose" maxlength={32} optional={true} value={now.purpose.clone()}
                hint="Used for a block when the request names no purpose"
                oninput={form.on(|f, v| f.purpose = v)}
            />
            <TextField
                id="pool-arin" label="ARIN parent net handle" maxlength={64} kind={InputKind::Code} optional={true}
                value={now.arin.clone()}
                hint="Such as NET-198-51-100-0-1. Blocks from this pool are then registered with ARIN. Leave empty to keep them internal"
                oninput={form.on(|f, v| f.arin = v)}
            />
            <CheckboxField
                id="pool-enabled" label="Enabled" checked={now.enabled}
                hint="A disabled pool gives out no new blocks" onchange={form.on(|f, v| f.enabled = v)}
            />
        </>
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn fields(form: &PoolText) -> Vec<&'static str> {
        form.check().unwrap_err().iter().map(|e| e.field).collect()
    }

    #[test]
    fn defaults_and_checks() {
        let mut form = PoolText::default();
        assert_eq!(fields(&form), ["pool-name", "pool-slug"]);
        form.name = " Lab ".into();
        form.slug = "lab".into();
        let pool = form.check().expect("valid");
        assert_eq!(
            (pool.name.as_str(), pool.enabled, pool.ip_family),
            ("Lab", true, 4)
        );
        assert_eq!((pool.min_prefix_length, pool.max_prefix_length), (24, 29));
        assert_eq!((pool.description, pool.fabric_id), (None, None));

        form.max = "23".into();
        assert_eq!(fields(&form), ["pool-max"]);
        form.max = "33".into();
        assert_eq!(fields(&form), ["pool-max"]);
        form.ip_family = 6;
        assert!(form.check().is_ok());
        form.min = String::new();
        assert_eq!(fields(&form), ["pool-min"]);
    }

    #[test]
    fn an_untouched_form_changes_nothing() {
        use crate::api::types::PoolPatch;
        let path = "tests/fixtures/api/pools.json";
        let page: crate::api::types::Page<Pool> =
            serde_json::from_str(&std::fs::read_to_string(path).expect(path)).expect(path);
        for pool in page.items {
            let settings = PoolText::from(pool.clone()).check().expect("valid");
            assert!(
                PoolPatch::between(&pool, &settings).is_empty(),
                "{}",
                pool.name
            );
        }
    }
}
