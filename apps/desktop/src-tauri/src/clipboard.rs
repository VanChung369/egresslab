use crate::controller::{MAIN_WINDOW, WINDOW_NOT_AUTHORIZED};
use std::{
    sync::{mpsc, Arc, Mutex, PoisonError},
    thread,
    time::Duration,
};
use tauri::{State, WebviewWindow};
use zeroize::Zeroizing;

const CLIPBOARD_UNAVAILABLE: &str = "CLIPBOARD_UNAVAILABLE";
const CLIPBOARD_TASK_FAILED: &str = "Clipboard task failed";
const SECRET_CLIPBOARD_TTL: Duration = Duration::from_secs(30);
// Another program may hold the clipboard for a moment, as Windows lets it.
const SECRET_CLEAR_ATTEMPTS: u32 = 5;
const SECRET_CLEAR_GAP: Duration = Duration::from_secs(1);
// The exit waits no longer for a clipboard owner that does not answer.
const EXIT_CLEAR_WAIT: Duration = Duration::from_secs(1);

trait TextBoard {
    // Err when the clipboard could not be read, Ok(None) when it holds no text.
    fn held_text(&mut self) -> Result<Option<Zeroizing<String>>, ()>;
    fn wipe(&mut self) -> bool;
}

impl TextBoard for arboard::Clipboard {
    fn held_text(&mut self) -> Result<Option<Zeroizing<String>>, ()> {
        match self.get_text() {
            Ok(text) => Ok(Some(Zeroizing::new(text))),
            Err(arboard::Error::ContentNotAvailable | arboard::Error::ConversionFailure) => {
                Ok(None)
            }
            Err(_) => Err(()),
        }
    }

    fn wipe(&mut self) -> bool {
        self.clear().is_ok()
    }
}

// Only while the clipboard still holds what the app copied: a later copy, the app's or another
// program's, stays.
fn clear_if_held(board: &mut impl TextBoard, copied: &str) -> Result<bool, &'static str> {
    match board.held_text().map_err(|()| CLIPBOARD_UNAVAILABLE)? {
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

fn system_board() -> Result<arboard::Clipboard, &'static str> {
    arboard::Clipboard::new().map_err(|_| CLIPBOARD_UNAVAILABLE)
}

// Windows would otherwise keep the secret in its clipboard history and sync it to the cloud clipboard.
#[cfg(windows)]
fn write_secret(board: &mut arboard::Clipboard, text: &str) -> Result<(), arboard::Error> {
    use arboard::SetExtWindows;
    board
        .set()
        .exclude_from_history()
        .exclude_from_cloud()
        .text(text)
}

#[cfg(not(windows))]
fn write_secret(board: &mut arboard::Clipboard, text: &str) -> Result<(), arboard::Error> {
    board.set_text(text)
}

// The exclusion markers go on after the text, so a write can fail with the secret already on the
// clipboard; it is taken back off then, as nothing would expire it, with the expiry's retries.
fn write_or_retract<B: TextBoard>(
    board: &mut B,
    text: &str,
    write: impl FnOnce(&mut B, &str) -> bool,
    gap: Duration,
) -> Result<(), &'static str> {
    if write(board, text) {
        return Ok(());
    }
    for attempt in 1..=SECRET_CLEAR_ATTEMPTS {
        if clear_if_held(board, text).is_ok() {
            break;
        }
        if attempt < SECRET_CLEAR_ATTEMPTS {
            thread::sleep(gap);
        }
    }
    Err(CLIPBOARD_UNAVAILABLE)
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
    // The write runs under the lock, so the secret held is the one last written; a refused write
    // keeps the earlier one held.
    fn copy(
        &self,
        secret: Zeroizing<String>,
        write: impl FnOnce(&str) -> Result<(), &'static str>,
    ) -> Result<u64, &'static str> {
        let mut copied = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        write(&secret)?;
        copied.copy += 1;
        copied.secret = Some(secret);
        Ok(copied.copy)
    }

    // None once a later copy replaced it or it was cleared.
    fn held(&self, copy: u64) -> Option<Zeroizing<String>> {
        let copied = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        (copied.copy == copy)
            .then(|| copied.secret.clone())
            .flatten()
    }

    fn forget(&self, copy: u64) {
        let mut copied = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        if copied.copy == copy {
            copied.secret = None;
        }
    }

    fn take(&self) -> Option<Zeroizing<String>> {
        self.0
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .secret
            .take()
    }

    // Kept when the clipboard cannot be reached on any attempt, for the exit to try again.
    fn expire<B: TextBoard>(
        &self,
        copy: u64,
        mut open: impl FnMut() -> Result<B, &'static str>,
        attempts: u32,
        gap: Duration,
    ) {
        for attempt in 1..=attempts {
            let Some(secret) = self.held(copy) else {
                return;
            };
            if open()
                .and_then(|mut board| clear_if_held(&mut board, &secret))
                .is_ok()
            {
                self.forget(copy);
                return;
            }
            if attempt < attempts {
                thread::sleep(gap);
            }
        }
    }

    // Called once the controller is stopped: a clipboard that does not answer, or a copy still being
    // written, delays the exit by EXIT_CLEAR_WAIT at most.
    pub fn clear_at_exit(self: &Arc<Self>) {
        self.clear_within(system_board, EXIT_CLEAR_WAIT);
    }

    fn clear_within<B: TextBoard>(
        self: &Arc<Self>,
        open: impl FnOnce() -> Result<B, &'static str> + Send + 'static,
        wait: Duration,
    ) -> bool {
        let copied = Arc::clone(self);
        let (done, cleared) = mpsc::channel();
        thread::spawn(move || {
            if let Some(secret) = copied.take() {
                if let Ok(mut board) = open() {
                    let _ = clear_if_held(&mut board, &secret);
                }
            }
            let _ = done.send(());
        });
        cleared.recv_timeout(wait).is_ok()
    }
}

// The write and its expiry are one step: a webview reload between them would leave the secret with no
// expiry. The board written through lives until the expiry, as an X11 clipboard with no manager loses
// its text with its last owner.
#[tauri::command]
pub async fn copy_secret(
    window: WebviewWindow,
    copied: State<'_, Arc<CopiedSecret>>,
    secret: String,
) -> Result<(), String> {
    let secret = Zeroizing::new(secret);
    if window.label() != MAIN_WINDOW {
        return Err(WINDOW_NOT_AUTHORIZED.into());
    }
    let copied = Arc::clone(copied.inner());
    tauri::async_runtime::spawn_blocking(move || {
        let mut owner = None;
        let copy = copied.copy(secret, |text| {
            let mut board = system_board()?;
            write_or_retract(
                &mut board,
                text,
                |b, t| write_secret(b, t).is_ok(),
                SECRET_CLEAR_GAP,
            )?;
            owner = Some(board);
            Ok(())
        })?;
        thread::spawn(move || {
            thread::sleep(SECRET_CLIPBOARD_TTL);
            copied.expire(copy, system_board, SECRET_CLEAR_ATTEMPTS, SECRET_CLEAR_GAP);
            drop(owner);
        });
        Ok(())
    })
    .await
    .map_err(|_| CLIPBOARD_TASK_FAILED.to_string())?
    .map_err(str::to_string)
}

#[cfg(test)]
mod tests {
    use super::*;

    struct FakeBoard {
        text: Option<String>,
        readable: bool,
        // Reads refused before the clipboard answers, as while another program holds it.
        busy_reads: u32,
        wipes: bool,
    }

    impl TextBoard for FakeBoard {
        fn held_text(&mut self) -> Result<Option<Zeroizing<String>>, ()> {
            if !self.readable {
                return Err(());
            }
            if self.busy_reads > 0 {
                self.busy_reads -= 1;
                return Err(());
            }
            Ok(self.text.clone().map(Zeroizing::new))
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
            readable: true,
            busy_reads: 0,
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
    fn a_failed_write_takes_the_secret_back() {
        let fails_late = |b: &mut FakeBoard, t: &str| {
            b.text = Some(t.to_owned());
            false
        };
        let gap = Duration::ZERO;

        let mut written = board(None, true);
        written.busy_reads = SECRET_CLEAR_ATTEMPTS - 1;
        assert_eq!(
            write_or_retract(&mut written, "s3cret", fails_late, gap),
            Err(CLIPBOARD_UNAVAILABLE)
        );
        assert_eq!(written.text, None);

        let mut held = board(None, true);
        held.busy_reads = SECRET_CLEAR_ATTEMPTS;
        assert_eq!(
            write_or_retract(&mut held, "s3cret", fails_late, gap),
            Err(CLIPBOARD_UNAVAILABLE)
        );
        assert_eq!(held.text.as_deref(), Some("s3cret"));

        let mut theirs = board(Some("their own copy"), true);
        assert_eq!(
            write_or_retract(&mut theirs, "s3cret", |_, _| false, gap),
            Err(CLIPBOARD_UNAVAILABLE)
        );
        assert_eq!(theirs.text.as_deref(), Some("their own copy"));

        let mut ok = board(None, true);
        let writes = |b: &mut FakeBoard, t: &str| {
            b.text = Some(t.to_owned());
            true
        };
        assert_eq!(write_or_retract(&mut ok, "s3cret", writes, gap), Ok(()));
        assert_eq!(ok.text.as_deref(), Some("s3cret"));
    }

    #[test]
    fn an_unreadable_clipboard_is_not_a_changed_one() {
        let mut busy = board(Some("s3cret"), true);
        busy.readable = false;
        assert_eq!(
            clear_if_held(&mut busy, "s3cret"),
            Err(CLIPBOARD_UNAVAILABLE)
        );
    }

    #[test]
    fn only_the_latest_copy_expires() {
        let copied = CopiedSecret::default();
        let first = copied
            .copy(Zeroizing::new("first".into()), |_| Ok(()))
            .unwrap();
        let second = copied
            .copy(Zeroizing::new("second".into()), |_| Ok(()))
            .unwrap();
        let mut opened = 0;
        copied.expire(
            first,
            || {
                opened += 1;
                Ok(board(Some("second"), true))
            },
            3,
            Duration::ZERO,
        );
        assert_eq!(opened, 0);
        assert_eq!(
            copied.held(second).as_deref().map(String::as_str),
            Some("second")
        );
    }

    #[test]
    fn a_refused_write_keeps_the_earlier_secret() {
        let copied = CopiedSecret::default();
        let first = copied
            .copy(Zeroizing::new("first".into()), |_| Ok(()))
            .unwrap();
        assert_eq!(
            copied.copy(Zeroizing::new("second".into()), |_| Err(
                CLIPBOARD_UNAVAILABLE
            )),
            Err(CLIPBOARD_UNAVAILABLE)
        );
        assert_eq!(
            copied.held(first).as_deref().map(String::as_str),
            Some("first")
        );
    }

    #[test]
    fn an_expiry_that_cleared_forgets_the_secret() {
        let copied = CopiedSecret::default();
        let copy = copied
            .copy(Zeroizing::new("s3cret".into()), |_| Ok(()))
            .unwrap();
        copied.expire(copy, || Ok(board(Some("s3cret"), true)), 3, Duration::ZERO);
        assert!(copied.held(copy).is_none());
        assert!(copied.take().is_none());
    }

    #[test]
    fn an_unreachable_clipboard_is_tried_again_and_left_for_the_exit() {
        let copied = CopiedSecret::default();
        let copy = copied
            .copy(Zeroizing::new("s3cret".into()), |_| Ok(()))
            .unwrap();
        let mut opened = 0;
        copied.expire(
            copy,
            || -> Result<FakeBoard, &'static str> {
                opened += 1;
                Err(CLIPBOARD_UNAVAILABLE)
            },
            3,
            Duration::ZERO,
        );
        assert_eq!(opened, 3);
        assert_eq!(copied.take().as_deref().map(String::as_str), Some("s3cret"));

        let copy = copied
            .copy(Zeroizing::new("s3cret".into()), |_| Ok(()))
            .unwrap();
        let mut attempt = 0;
        copied.expire(
            copy,
            || {
                attempt += 1;
                let mut held = board(Some("s3cret"), true);
                held.readable = attempt > 1;
                Ok(held)
            },
            3,
            Duration::ZERO,
        );
        assert_eq!(attempt, 2);
        assert!(copied.take().is_none());
    }

    #[test]
    fn the_exit_clears_a_secret_not_yet_expired() {
        let copied = Arc::new(CopiedSecret::default());
        copied
            .copy(Zeroizing::new("s3cret".into()), |_| Ok(()))
            .unwrap();
        assert!(copied.clear_within(|| Ok(board(Some("s3cret"), true)), Duration::from_secs(5)));
        assert!(copied.take().is_none());
    }

    #[test]
    fn the_exit_waits_no_longer_than_its_bound() {
        let wait = Duration::from_millis(100);
        let copied = Arc::new(CopiedSecret::default());
        copied
            .copy(Zeroizing::new("s3cret".into()), |_| Ok(()))
            .unwrap();
        let (_owner, silent) = mpsc::channel::<()>();
        let started = std::time::Instant::now();
        assert!(!copied.clear_within(
            move || -> Result<FakeBoard, &'static str> {
                let _ = silent.recv();
                Err(CLIPBOARD_UNAVAILABLE)
            },
            wait
        ));
        assert!(started.elapsed() < Duration::from_secs(2));

        let writing = Arc::new(CopiedSecret::default());
        let held = writing.0.lock().unwrap();
        let started = std::time::Instant::now();
        assert!(!writing.clear_within(|| Ok(board(None, true)), wait));
        assert!(started.elapsed() < Duration::from_secs(2));
        drop(held);
    }
}
