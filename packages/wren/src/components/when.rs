use wasm_bindgen::JsValue;
use yew::prelude::*;

#[derive(Properties, PartialEq)]
pub struct WhenProps {
    /// RFC 3339, as the API sends it.
    pub at: AttrValue,
}

/// A date and time in the user's own format and time zone.
#[component]
pub fn When(p: &WhenProps) -> Html {
    let date = js_sys::Date::new(&JsValue::from_str(&p.at));
    if date.get_time().is_nan() {
        return html! { <span>{ &p.at }</span> };
    }
    // Two parts, so that a narrow column breaks between them and not inside.
    let day = date.to_locale_date_string("default", &option("dateStyle", "medium"));
    let time = date.to_locale_time_string_with_options("default", &option("timeStyle", "short"));
    html! {
        <time datetime={p.at.clone()} class="tabular-nums">
            <span class="whitespace-nowrap">{ String::from(day) }</span>
            { " " }
            <span class="whitespace-nowrap">{ String::from(time) }</span>
        </time>
    }
}

fn option(key: &str, value: &str) -> JsValue {
    let options = js_sys::Object::new();
    // A fresh plain object takes any property.
    let _ = js_sys::Reflect::set(&options, &key.into(), &value.into());
    options.into()
}
