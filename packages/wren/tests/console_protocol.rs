//! console-sdk against protocol v1 as deployed consoles speak it.
//!
//! `fixtures/console` is a copy of `crates/console-protocol/tests/fixtures`
//! (without `tools_v1`) from usg-ops-console at
//! 281ab8ca197c6183d32d0877c6174bd0a4187977. It is frozen: if a new SDK
//! revision fails here, its wire format changed. Do not update the copy to
//! make the test pass.
#![cfg(not(target_arch = "wasm32"))]

use console_sdk::{PROTOCOL_VERSION, ToolToShell, decode, encode};
use serde_json::Value;
use std::collections::BTreeSet;
use std::path::{Path, PathBuf};

const CONSOLE: &str = "https://console.example.test";

fn dir() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures/console")
}

fn read(file: &str) -> String {
    let text = std::fs::read_to_string(dir().join(file)).expect(file);
    text.trim_end().to_owned()
}

fn json(text: &str) -> Value {
    serde_json::from_str(text).expect("JSON")
}

fn messages(direction: &str) -> Vec<Value> {
    let manifest = json(&read("MANIFEST.json"));
    assert_eq!(manifest["format_version"], 1);
    assert_eq!(manifest["protocol"], PROTOCOL_VERSION);
    let all = manifest["fixtures"].as_array().expect("fixtures").iter();
    let found: Vec<Value> = all
        .filter(|e| e["kind"] == "sdk-message" && e["direction"] == direction)
        .cloned()
        .collect();
    assert!(!found.is_empty(), "{direction}");
    found
}

/// The JSON a decoded message must encode back to.
fn canonical(entry: &Value) -> Value {
    let file = entry["canonical"].as_str().or(entry["file"].as_str());
    json(&read(file.expect("file")))
}

#[test]
fn messages_from_the_console_decode() {
    for entry in messages("shell-to-tool") {
        let file = entry["file"].as_str().expect("file");
        let text = read(file);
        let got = decode(CONSOLE, CONSOLE, &text);
        match entry["expect"].as_str().expect("expect") {
            "decode" => {
                let message = got.expect(file).expect(file);
                let back = json(&message.to_json().expect(file));
                assert_eq!(back, canonical(&entry), "{file}");
            }
            "ignore" => assert!(matches!(got, Ok(None)), "{file}"),
            "malformed" | "too_large" => assert!(got.is_err(), "{file}"),
            other => panic!("{file}: unknown expectation {other}"),
        }
        // Another origin is refused whatever the message says.
        assert!(
            decode("https://evil.example", CONSOLE, &text).is_err(),
            "{file}"
        );
    }
}

#[test]
fn messages_to_the_console_keep_their_form() {
    for entry in messages("tool-to-shell") {
        if entry["expect"] != "decode" {
            continue;
        }
        let file = entry["file"].as_str().expect("file");
        let message = ToolToShell::from_json(&read(file))
            .expect(file)
            .expect(file);
        assert_eq!(
            json(&encode(&message).expect(file)),
            canonical(&entry),
            "{file}"
        );
    }
}

#[test]
fn every_fixture_is_used() {
    let mut listed = BTreeSet::new();
    for entry in messages("shell-to-tool")
        .into_iter()
        .chain(messages("tool-to-shell"))
    {
        for key in ["file", "canonical"] {
            listed.extend(entry[key].as_str().map(str::to_owned));
        }
    }
    for sub in ["sdk_v1", "sdk_v1_cases"] {
        for file in std::fs::read_dir(dir().join(sub)).expect(sub) {
            let name = file.expect(sub).file_name().into_string().expect("UTF-8");
            assert!(listed.contains(&format!("{sub}/{name}")), "{sub}/{name}");
        }
    }
}
