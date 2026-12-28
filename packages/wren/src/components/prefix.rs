use yew::prelude::*;

#[derive(Properties, PartialEq)]
pub struct PrefixProps {
    /// "198.51.100.0/28" or "2001:db8::/48".
    pub value: AttrValue,
    /// For a page or dialog heading.
    #[prop_or_default]
    pub large: bool,
}

/// An address block. The length is set apart so that blocks of one size line
/// up by eye; copied text stays the plain prefix.
#[component]
pub fn Prefix(p: &PrefixProps) -> Html {
    let (network, length) = match p.value.rfind('/') {
        Some(at) => p.value.split_at(at),
        None => (p.value.as_str(), ""),
    };
    html! {
        <span class={classes!("prefix", p.large.then_some("text-xl"))}>
            { network }<span class="text-accent">{ length }</span>
        </span>
    }
}

/// The size of a block in plain terms: "16 addresses", "256 /64 subnets".
/// `None` if the length does not fit the family.
pub fn block_size(ip_family: i16, prefix_length: i16) -> Option<String> {
    let length = u32::try_from(prefix_length).ok()?;
    let (free, noun) = match ip_family {
        4 => (32_u32.checked_sub(length)?, "address"),
        6 if length <= 64 => (64 - length, "/64 subnet"),
        6 => (128_u32.checked_sub(length)?, "address"),
        _ => return None,
    };
    let count = 1_u128 << free;
    let plural = match (count, noun) {
        (1, _) => "",
        (_, "address") => "es",
        _ => "s",
    };
    Some(format!("{} {noun}{plural}", grouped(count)))
}

/// 65536 as "65,536".
fn grouped(n: u128) -> String {
    let digits = n.to_string();
    let mut out = String::with_capacity(digits.len() * 4 / 3);
    for (i, d) in digits.chars().enumerate() {
        if i > 0 && (digits.len() - i).is_multiple_of(3) {
            out.push(',');
        }
        out.push(d);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sizes_in_plain_terms() {
        for (family, length, want) in [
            (4, 28, Some("16 addresses")),
            (4, 32, Some("1 address")),
            (4, 20, Some("4,096 addresses")),
            (4, 0, Some("4,294,967,296 addresses")),
            (6, 64, Some("1 /64 subnet")),
            (6, 56, Some("256 /64 subnets")),
            (6, 48, Some("65,536 /64 subnets")),
            (6, 0, Some("18,446,744,073,709,551,616 /64 subnets")),
            (6, 127, Some("2 addresses")),
            (6, 128, Some("1 address")),
            (4, 33, None),
            (6, 129, None),
            (4, -1, None),
            (5, 24, None),
        ] {
            assert_eq!(
                block_size(family, length).as_deref(),
                want,
                "v{family} /{length}"
            );
        }
    }
}
