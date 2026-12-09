use crate::controller::{MAIN_WINDOW, WINDOW_NOT_AUTHORIZED};
use std::{
    sync::{Arc, Mutex, PoisonError},
    thread,
    time::Duration,
};
use tauri::{State, WebviewWindow};
use zeroize::Zeroizing;

const CLIPBOARD_UNAVAILABLE: &str = "CLIPBOARD_UNAVAILABLE";
const SECRET_CLIPBOARD_TTL: Duration = Duration::from_secs(30);

trait TextBoard {
    fn held_text(&mut self) -> Option<Zeroizing<String>>;
    fn wipe(&mut self) -> bool;
}

impl TextBoard for arboard::Clipboard {
    fn held_text(&mut self) -> Option<Zeroizing<String>> {
        self.get_text().ok().map(Zeroizing::new)
    }

    fn wipe(&mut self) -> bool {
        self.clear().is_ok()
    }
}

// Only while the clipboard still holds what the app copied: a later copy, the app's or another
// program's, stays.
fn clear_if_held(board: &mut impl TextBoard, copied: &str) -> Result<bool, &'static str> {
    match board.held_text() {
        Some(held) if held.as_str() == copied => {
            if board.wipe() {
                Ok(true)
            } else {
                Err(CLIPBOARD_UNAVAILABLE)
            }
        }
        _ => Ok(false),
    }
}

// The last secret copied through the app, until its expiry or the app's exit clears it.
#[derive(Default)]
pub struct CopiedSecret(Mutex<CopiedText>);

#[derive(Default)]
struct CopiedText {
    copy: u64,
    secret: Option<Zeroizing<String>>,
}

impl CopiedSecret {
    fn hold(&self, secret: Zeroizing<String>) -> u64 {
        let mut copied = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        copied.copy += 1;
        copied.secret = Some(secret);
        copied.copy
    }

    // With a copy's number: None once a later copy replaced it.
    fn take(&self, copy: Option<u64>) -> Option<Zeroizing<String>> {
        let mut copied = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        if copy.is_some_and(|copy| copy != copied.copy) {
            return None;
        }
        copied.secret.take()
    }

    pub fn clear_at_exit(&self) {
        clear_system_board(self.take(None));
    }
}

fn clear_system_board(secret: Option<Zeroizing<String>>) {
    if let (Some(secret), Ok(mut board)) = (secret, arboard::Clipboard::new()) {
        let _ = clear_if_held(&mut board, &secret);
    }
}

// Natively, as the webview may not read or write the clipboard without a user gesture, and a
// reload of the webview ends its timers.
#[tauri::command]
pub fn expire_copied_secret(
    window: WebviewWindow,
    copied: State<'_, Arc<CopiedSecret>>,
    secret: String,
) -> Result<(), String> {
    let secret = Zeroizing::new(secret);
    if window.label() != MAIN_WINDOW {
        return Err(WINDOW_NOT_AUTHORIZED.into());
    }
    let copied = Arc::clone(copied.inner());
    let copy = copied.hold(secret);
    thread::spawn(move || {
        thread::sleep(SECRET_CLIPBOARD_TTL);
        clear_system_board(copied.take(Some(copy)));
    });
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    struct FakeBoard {
        text: Option<String>,
        wipes: bool,
    }

    impl TextBoard for FakeBoard {
        fn held_text(&mut self) -> Option<Zeroizing<String>> {
            self.text.clone().map(Zeroizing::new)
        }

        fn wipe(&mut self) -> bool {
            if self.wipes {
                self.text = None;
            }
            self.wipes
        }
    }

    fn board(text: Option<&str>, wipes: bool) -> FakeBoard {
        FakeBoard {
            text: text.map(str::to_owned),
            wipes,
        }
    }

    #[test]
    fn clears_only_the_copied_secret() {
        let mut held = board(Some("s3cret"), true);
        assert_eq!(clear_if_held(&mut held, "s3cret"), Ok(true));
        assert_eq!(held.text, None);

        let mut changed = board(Some("their own copy"), true);
        assert_eq!(clear_if_held(&mut changed, "s3cret"), Ok(false));
        assert_eq!(changed.text.as_deref(), Some("their own copy"));

        assert_eq!(clear_if_held(&mut board(None, true), "s3cret"), Ok(false));
        assert_eq!(
            clear_if_held(&mut board(Some("s3cret"), false), "s3cret"),
            Err(CLIPBOARD_UNAVAILABLE)
        );
    }

    #[test]
    fn only_the_latest_copy_expires_and_only_once() {
        let copied = CopiedSecret::default();
        let first = copied.hold(Zeroizing::new("first".into()));
        let second = copied.hold(Zeroizing::new("second".into()));
        assert!(copied.take(Some(first)).is_none());
        assert_eq!(
            copied.take(Some(second)).as_deref().map(String::as_str),
            Some("second")
        );
        assert!(copied.take(Some(second)).is_none());
        assert!(copied.take(None).is_none());
    }

    #[test]
    fn the_exit_takes_a_secret_not_yet_expired() {
        let copied = CopiedSecret::default();
        let copy = copied.hold(Zeroizing::new("s3cret".into()));
        assert_eq!(
            copied.take(None).as_deref().map(String::as_str),
            Some("s3cret")
        );
        assert!(copied.take(Some(copy)).is_none());
    }
}
