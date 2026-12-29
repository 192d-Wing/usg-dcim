//! Building blocks for the screens. Text from the API goes in as text; none of
//! these takes raw HTML.

mod button;
mod combobox;
mod dialog;
mod fields;
mod live;
mod prefix;
mod state;
mod status;
mod table;
mod when;

pub use button::{Button, Variant};
pub use combobox::{ComboBox, Entry, has_focus};
pub use dialog::{Confirm, Dialog, DialogActions};
pub use fields::{
    CheckboxField, Choice, ErrorSummary, FieldError, InputKind, SelectField, TextArea, TextField,
    error_for, focus_field,
};
pub use live::{Announcer, use_announce};
pub use prefix::{Prefix, block_size};
pub use state::{Empty, ErrorState, Loading, Problem};
pub use status::{AllocationState, ArinState, Badge, RequestState, Tone};
pub use table::{Column, DataTable, Row};
pub use when::When;
