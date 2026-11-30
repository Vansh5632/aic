fn main() {
    if std::env::args().nth(1).as_deref() == Some("--version") {
        println!("aic-launcher {}", env!("CARGO_PKG_VERSION"));
        return;
    }
    if let Err(err) = aic_launcher::run() {
        eprintln!("aic-launcher: {err}");
        std::process::exit(1);
    }
}
