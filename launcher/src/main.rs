fn main() {
    if std::env::args().nth(1).as_deref() == Some("--version") {
        println!("aic-launcher {}", env!("CARGO_PKG_VERSION"));
        return;
    }
    if std::env::args().nth(1).as_deref() == Some("terminal") {
        let args: Vec<String> = std::env::args().collect();
        if let Err(err) = aic_launcher::run_terminal(&args) {
            eprintln!("aic-launcher: {err}");
            std::process::exit(1);
        }
        return;
    }
    if let Err(err) = aic_launcher::run() {
        eprintln!("aic-launcher: {err}");
        std::process::exit(1);
    }
}
