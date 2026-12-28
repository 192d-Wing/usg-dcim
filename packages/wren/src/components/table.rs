use yew::prelude::*;

#[derive(Clone, Debug, PartialEq)]
pub struct Column {
    pub label: AttrValue,
    /// The header is read out but not shown, for a column of buttons.
    pub quiet: bool,
}

impl Column {
    pub fn new(label: impl Into<AttrValue>) -> Self {
        Self {
            label: label.into(),
            quiet: false,
        }
    }

    pub fn quiet(label: impl Into<AttrValue>) -> Self {
        Self {
            label: label.into(),
            quiet: true,
        }
    }
}

#[derive(Clone, Debug, PartialEq)]
pub struct Row {
    /// Stable identity, usually the row's id.
    pub key: String,
    /// One per column. The first names the row.
    pub cells: Vec<Html>,
}

#[derive(Properties, PartialEq)]
pub struct DataTableProps {
    /// What the table holds, with a count: "Requests (12)".
    pub caption: AttrValue,
    /// Next to the caption: which part of the list this is.
    #[prop_or_default]
    pub note: Option<AttrValue>,
    /// Set to move focus to the table, which is then read out by its caption.
    #[prop_or_default]
    pub heading: NodeRef,
    pub columns: Vec<Column>,
    pub rows: Vec<Row>,
}

/// A table that turns into stacked records when its container is narrow.
///
/// Changing `display` makes browsers drop table semantics, so the roles are
/// spelled out. In the stacked form each value shows its column label; the
/// labels are hidden from assistive technology, which still has the headers.
#[component]
pub fn DataTable(p: &DataTableProps) -> Html {
    let head = p.columns.iter().map(|c| {
        html! {
            <th role="columnheader" scope="col" class="px-3 py-2 text-left align-bottom text-xs font-semibold text-muted">
                if c.quiet {
                    <span class="sr-only">{ &c.label }</span>
                } else {
                    { &c.label }
                }
            </th>
        }
    });
    let body = p.rows.iter().map(|row| {
        let cells = row.cells.iter().zip(&p.columns).enumerate().map(|(i, (cell, column))| {
            let label = html! {
                if i > 0 && !column.quiet {
                    <span aria-hidden="true" class="w-28 shrink-0 text-xs text-muted @4xl:hidden">{ &column.label }</span>
                }
            };
            let content = html! { <div class="min-w-0">{ cell.clone() }</div> };
            let class = "flex items-baseline gap-3 px-3 py-1 text-left align-baseline font-normal wrap-break-word \
                         @4xl:table-cell @4xl:py-2.5";
            if i == 0 {
                html! { <th role="rowheader" scope="row" {class}>{ label }{ content }</th> }
            } else {
                html! { <td role="cell" {class}>{ label }{ content }</td> }
            }
        });
        html! {
            <tr key={row.key.clone()} role="row" class="block border-t border-line py-2 hover:bg-page @4xl:table-row @4xl:py-0">
                { for cells }
            </tr>
        }
    });
    html! {
        <div class="@container">
            <table
                role="table" ref={p.heading.clone()} tabindex="-1"
                class="block w-full scroll-mt-20 border-b border-line bg-raised outline-none @4xl:table"
            >
                <caption class="block bg-page pb-2 text-left font-semibold @4xl:table-caption">
                    { &p.caption }
                    if let Some(note) = &p.note {
                        <span class="ml-2 font-normal text-muted">{ note }</span>
                    }
                </caption>
                <thead role="rowgroup" class="sr-only @4xl:not-sr-only @4xl:table-header-group">
                    <tr role="row">{ for head }</tr>
                </thead>
                <tbody role="rowgroup" class="block @4xl:table-row-group">{ for body }</tbody>
            </table>
        </div>
    }
}
