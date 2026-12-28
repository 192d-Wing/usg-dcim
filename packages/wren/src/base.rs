//! Where the app is mounted. The only source is `<base href>` in the HTML
//! entry file nginx served; every router, asset and API path derives from it.

use yew::prelude::*;

/// Standalone mount point, on the same origin as finch and otter-go.
pub const STANDALONE: &str = "/lir";
/// Embedded mount point, on the tool's own origin behind the console gateway.
pub const EMBEDDED: &str = "/t/lir";

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Base {
    Standalone,
    Embedded,
}

impl Base {
    /// `path` is the pathname of the document's base URL. Anything that is
    /// not the console mount point is standalone.
    pub fn from_path(path: &str) -> Self {
        if path.strip_suffix('/').unwrap_or(path) == EMBEDDED {
            Self::Embedded
        } else {
            Self::Standalone
        }
    }

    pub fn from_document() -> Self {
        let href = web_sys::window()
            .and_then(|w| w.document())
            .and_then(|d| d.query_selector("base[href]").ok().flatten())
            .and_then(|b| b.get_attribute("href"))
            .unwrap_or_default();
        Self::from_path(&href)
    }

    /// Router basename, without a trailing slash.
    pub fn router(self) -> &'static str {
        match self {
            Self::Standalone => STANDALONE,
            Self::Embedded => EMBEDDED,
        }
    }

    /// Same-origin URL for an API path such as `/api/v1/lir/pools`. The
    /// standalone API is at the origin root, not under `/lir`.
    pub fn api(self, path: &str) -> String {
        debug_assert!(path.starts_with("/api/"), "not an API path: {path}");
        match self {
            Self::Standalone => path.to_owned(),
            Self::Embedded => format!("{EMBEDDED}{path}"),
        }
    }
}

/// The mount point provided by [`crate::app::App`].
#[hook]
pub fn use_base() -> Base {
    use_context().unwrap_or(Base::Standalone)
}

/// True when another document frames this one.
pub fn is_framed() -> bool {
    let Some(window) = web_sys::window() else {
        return false;
    };
    window
        .parent()
        .ok()
        .flatten()
        .is_some_and(|parent| parent != window)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn base_from_path() {
        assert_eq!(Base::from_path("/lir/"), Base::Standalone);
        assert_eq!(Base::from_path("/t/lir/"), Base::Embedded);
        assert_eq!(Base::from_path("/t/lir"), Base::Embedded);
        for other in ["", "/", "/t/lirx/", "/t/dcim/", "/lir/t/lir/"] {
            assert_eq!(Base::from_path(other), Base::Standalone, "{other}");
        }
    }

    #[test]
    fn api_urls() {
        let path = "/api/v1/lir/pools?limit=500";
        assert_eq!(Base::Standalone.api(path), path);
        assert_eq!(Base::Embedded.api(path), format!("/t/lir{path}"));
    }
}
