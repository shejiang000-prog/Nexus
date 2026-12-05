//! Command-line tools (Codex, git, npm, curl, ...) ignore the WinINet proxy and
//! read HTTP_PROXY/HTTPS_PROXY instead. While Nexus owns the system proxy it
//! also owns these current-user variables. The previous values are journaled
//! before any write; a later writer's values are never overwritten on restore.
//! Callers hold the system proxy lock.
use std::{collections::BTreeMap, fs, path::Path, ptr::null_mut};

type Result<T> = std::result::Result<T, &'static str>;
const ERROR: &str = "proxy-error";
const JOURNAL: &str = "proxy-env.journal";
const PENDING: &str = "proxy-env.pending";
const NO_PROXY: &str = "localhost,127.0.0.1,::1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,.local";
const REG_SZ: u32 = 1;
const REG_EXPAND_SZ: u32 = 2;

/// A string value and whether it is REG_EXPAND_SZ.
type Value = Option<(String, bool)>;

trait Store {
    fn read(&self, name: &str) -> Result<Value>;
    fn write(&self, name: &str, value: &Value) -> Result<()>;
    fn notify(&self);
}

fn ours(port: u16) -> [(&'static str, String); 3] {
    let url = format!("http://127.0.0.1:{port}");
    [("HTTP_PROXY", url.clone()), ("HTTPS_PROXY", url), ("NO_PROXY", NO_PROXY.into())]
}

type Journal = (u16, BTreeMap<String, Value>);

fn load(dir: &Path) -> Result<Option<Journal>> {
    match fs::read(dir.join(JOURNAL)) {
        Ok(data) => serde_json::from_slice(&data).map(Some).map_err(|_| ERROR),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(_) => Err(ERROR),
    }
}

fn restore_with(store: &impl Store, dir: &Path) -> Result<()> {
    let _ = fs::remove_file(dir.join(PENDING));
    let Some((port, before)) = load(dir)? else {
        return Ok(());
    };
    for (name, value) in ours(port) {
        // Only undo our own value; another program's later change stays.
        if store.read(name)? == Some((value, false)) {
            store.write(name, before.get(name).ok_or(ERROR)?)?;
        }
    }
    fs::remove_file(dir.join(JOURNAL)).map_err(|_| ERROR)?;
    store.notify();
    Ok(())
}

fn set_with(store: &impl Store, dir: &Path, port: u16) -> Result<()> {
    restore_with(store, dir)?;
    let mut before = BTreeMap::new();
    for (name, _) in ours(port) {
        before.insert(name.to_string(), store.read(name)?);
    }
    let data = serde_json::to_vec(&(port, before)).map_err(|_| ERROR)?;
    fs::write(dir.join(PENDING), data).map_err(|_| ERROR)?;
    fs::rename(dir.join(PENDING), dir.join(JOURNAL)).map_err(|_| ERROR)?;
    let result = ours(port).iter().try_for_each(|(name, value)| store.write(name, &Some((value.clone(), false))));
    store.notify();
    result
}

pub fn set(dir: &Path, port: u16) -> Result<()> {
    set_with(&Registry, dir, port)
}

pub fn restore(dir: &Path) -> Result<()> {
    restore_with(&Registry, dir)
}

pub fn pending(dir: &Path) -> bool {
    dir.join(JOURNAL).exists() || dir.join(PENDING).exists()
}

struct Registry;

fn wide(s: &str) -> Vec<u16> {
    s.encode_utf16().chain([0]).collect()
}

impl Registry {
    fn open(&self) -> Result<isize> {
        let mut key = 0;
        // HKEY_CURRENT_USER\Environment, KEY_QUERY_VALUE | KEY_SET_VALUE.
        let hkcu = 0x8000_0001u32 as i32 as isize;
        if unsafe { RegOpenKeyExW(hkcu, wide("Environment").as_ptr(), 0, 3, &mut key) } != 0 {
            return Err(ERROR);
        }
        Ok(key)
    }
}

impl Store for Registry {
    fn read(&self, name: &str) -> Result<Value> {
        let key = self.open()?;
        let name = wide(name);
        let (mut kind, mut size) = (0, 0);
        let mut status = unsafe { RegQueryValueExW(key, name.as_ptr(), null_mut(), &mut kind, null_mut(), &mut size) };
        let mut buf = vec![0u16; size as usize / 2 + 1];
        if status == 0 {
            size = (buf.len() * 2) as u32;
            status = unsafe { RegQueryValueExW(key, name.as_ptr(), null_mut(), &mut kind, buf.as_mut_ptr().cast(), &mut size) };
        }
        unsafe { RegCloseKey(key) };
        match status {
            2 => Ok(None), // ERROR_FILE_NOT_FOUND
            0 if kind == REG_SZ || kind == REG_EXPAND_SZ => {
                buf.truncate(size as usize / 2);
                while buf.last() == Some(&0) {
                    buf.pop();
                }
                Ok(Some((String::from_utf16(&buf).map_err(|_| ERROR)?, kind == REG_EXPAND_SZ)))
            }
            _ => Err(ERROR),
        }
    }

    fn write(&self, name: &str, value: &Value) -> Result<()> {
        let key = self.open()?;
        let name = wide(name);
        let status = match value {
            None => match unsafe { RegDeleteValueW(key, name.as_ptr()) } {
                2 => 0,
                status => status,
            },
            Some((text, expand)) => {
                let data = wide(text);
                let kind = if *expand { REG_EXPAND_SZ } else { REG_SZ };
                unsafe { RegSetValueExW(key, name.as_ptr(), 0, kind, data.as_ptr().cast(), (data.len() * 2) as u32) }
            }
        };
        unsafe { RegCloseKey(key) };
        if status == 0 { Ok(()) } else { Err(ERROR) }
    }

    fn notify(&self) {
        // Explorer reloads its environment, so programs opened afterwards see it.
        let mut result = 0;
        unsafe {
            SendMessageTimeoutW(0xffff, 0x001A, 0, wide("Environment").as_ptr() as isize, 2, 3000, &mut result);
        }
    }
}

#[link(name = "advapi32")]
extern "system" {
    fn RegOpenKeyExW(key: isize, subkey: *const u16, options: u32, access: u32, result: *mut isize) -> i32;
    fn RegQueryValueExW(key: isize, name: *const u16, reserved: *mut u32, kind: *mut u32, data: *mut u8, size: *mut u32) -> i32;
    fn RegSetValueExW(key: isize, name: *const u16, reserved: u32, kind: u32, data: *const u8, size: u32) -> i32;
    fn RegDeleteValueW(key: isize, name: *const u16) -> i32;
    fn RegCloseKey(key: isize) -> i32;
}
#[link(name = "user32")]
extern "system" {
    fn SendMessageTimeoutW(window: isize, message: u32, wparam: usize, lparam: isize, flags: u32, timeout: u32, result: *mut usize) -> isize;
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::{cell::RefCell, collections::HashMap};

    #[derive(Default)]
    struct Fake(RefCell<HashMap<String, (String, bool)>>);
    impl Store for Fake {
        fn read(&self, name: &str) -> Result<Value> {
            Ok(self.0.borrow().get(name).cloned())
        }
        fn write(&self, name: &str, value: &Value) -> Result<()> {
            match value {
                Some(v) => self.0.borrow_mut().insert(name.into(), v.clone()),
                None => self.0.borrow_mut().remove(name),
            };
            Ok(())
        }
        fn notify(&self) {}
    }

    #[test]
    fn owns_and_restores_proxy_variables() {
        let dir = std::env::temp_dir().join(format!("nexus-env-{}", std::process::id()));
        fs::create_dir_all(&dir).unwrap();
        let store = Fake::default();
        store.write("NO_PROXY", &Some(("%CORP%".into(), true))).unwrap();
        set_with(&store, &dir, 21809).unwrap();
        assert_eq!(store.read("HTTPS_PROXY").unwrap(), Some(("http://127.0.0.1:21809".into(), false)));
        assert!(pending(&dir));
        // A crash before restore: the next set first puts the old values back.
        set_with(&store, &dir, 30000).unwrap();
        assert_eq!(store.read("HTTP_PROXY").unwrap(), Some(("http://127.0.0.1:30000".into(), false)));
        // Another program changed one variable meanwhile; keep its value.
        store.write("HTTP_PROXY", &Some(("http://corp:8080".into(), false))).unwrap();
        restore_with(&store, &dir).unwrap();
        assert_eq!(store.read("HTTP_PROXY").unwrap(), Some(("http://corp:8080".into(), false)));
        assert_eq!(store.read("HTTPS_PROXY").unwrap(), None);
        assert_eq!(store.read("NO_PROXY").unwrap(), Some(("%CORP%".into(), true)));
        assert!(!pending(&dir));
        restore_with(&store, &dir).unwrap();
        fs::remove_dir_all(&dir).unwrap();
    }
}
