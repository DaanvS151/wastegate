package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

const usage = `Wastegate %s: see and manage what takes up space in Azure Storage and Microsoft Fabric OneLake.

Usage:
  wastegate [options]                                open the app
  wastegate [options] <account>[/<container>[/<folder>]]   open the app and scan
  wastegate report [options] <target> [-o file.html|file.json]   write a report, no app

Sign-in (the app also offers every method on its start screen):
  --method cli|browser|device|sp|cert|mi|powershell|azd|env|default   Microsoft Entra ID
  --tenant, --client-id     for browser, device, sp, cert and mi
  --key / AZURE_STORAGE_KEY                     account key
  --sas / AZURE_STORAGE_SAS_TOKEN               SAS token or SAS URL
  --conn / AZURE_STORAGE_CONNECTION_STRING      connection string
  Service principal secrets come from AZURE_CLIENT_SECRET, certificates from --cert.
  Entra ID needs the "Storage Blob Data Reader" role to scan, "Storage Blob Data Contributor"
  to change data. Microsoft Fabric workspaces open in the app after an Entra ID sign-in.

Read-only:
  --read-only / WASTEGATE_READ_ONLY=1   look, don't touch: no deletes, tier changes, uploads,
                                        edits, lifecycle rules or undo, whatever the sign-in allows

Options:
`

var errUsage = errors.New("usage")

type options struct {
	out, key, sas, conn, include       string
	method, tenant, clientID, certPath string
	jobs, topFiles, maxNodes, port     int
	noOpen, browser, showVersion       bool
	readOnly                           bool
}

type target struct {
	account    string
	serviceURL string // ends in "/"
	container  string
	prefix     string // "" or ends in "/"
}

// Build is what the wastegate command knows about itself: its version and the
// licence texts it carries.
type Build struct {
	Version string
	License string // LICENSE
	Notices string // THIRD_PARTY_NOTICES.txt
}

// Main runs Wastegate with the command line's arguments (without the program
// name) and returns the exit code: 0, 1 on an error, 2 for a usage mistake.
func Main(b Build, args []string) int {
	version, licenseText, thirdPartyNotices = b.Version, b.License, b.Notices
	// Scans mostly wait on the network, so trade idle CPU for a smaller heap.
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	attachConsole()
	err := run(args)
	switch {
	case errors.Is(err, errUsage) || errors.Is(err, flag.ErrHelp):
		return 2
	case err != nil:
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

func run(argv []string) error {
	if len(argv) > 0 && argv[0] == "report" {
		return runReport(argv[1:])
	}
	return runApp(argv)
}

func parseArgs(argv []string) (options, []string, func(), error) {
	var o options
	fs := flag.NewFlagSet("wastegate", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), usage, version)
		fs.PrintDefaults()
	}
	fs.StringVar(&o.out, "o", "", "report: output file, .html (default) or .json")
	fs.IntVar(&o.jobs, "j", 128, "folders listed in parallel")
	fs.StringVar(&o.method, "method", "", "Entra ID sign-in method")
	fs.StringVar(&o.tenant, "tenant", "", "Entra ID tenant ID")
	fs.StringVar(&o.clientID, "client-id", "", "app (client) ID for a service principal or user-assigned managed identity")
	fs.StringVar(&o.certPath, "cert", "", "certificate file (PEM or PKCS#12) for --method cert")
	fs.StringVar(&o.conn, "conn", os.Getenv("AZURE_STORAGE_CONNECTION_STRING"), "connection string")
	fs.StringVar(&o.sas, "sas", os.Getenv("AZURE_STORAGE_SAS_TOKEN"), "SAS token or SAS URL")
	fs.StringVar(&o.key, "key", os.Getenv("AZURE_STORAGE_KEY"), "account key")
	fs.StringVar(&o.include, "include", "", "also count hidden data: versions,snapshots,deleted (or all)")
	fs.IntVar(&o.topFiles, "top-files", 1000, "biggest blobs kept by name per folder; the rest are summed")
	fs.IntVar(&o.maxNodes, "max-nodes", 250000, "most items sent to the treemap; the smallest are summed")
	fs.IntVar(&o.port, "port", 0, "app: port to listen on (default: any free port)")
	fs.BoolVar(&o.noOpen, "no-open", false, "don't open a window")
	fs.BoolVar(&o.browser, "browser", false, "app: open in a normal browser tab instead of an app window")
	fs.BoolVar(&o.showVersion, "version", false, "print the version")
	fs.BoolVar(&o.readOnly, "read-only", envOn("WASTEGATE_READ_ONLY"), "app: change nothing in Azure, whatever the sign-in allows")
	var pos []string
	for { // allow flags after the target too
		if err := fs.Parse(argv); err != nil {
			return o, nil, nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		argv = fs.Args()[1:]
	}
	o.jobs = max(o.jobs, 1)
	return o, pos, fs.Usage, nil
}

// specFrom turns flags into a sign-in; it returns an empty method when none was asked for.
func specFrom(o options, t *target) authSpec {
	acct, endpoint := "", ""
	if t != nil {
		acct, endpoint = t.account, t.serviceURL
	}
	switch {
	case o.conn != "":
		return authSpec{Method: "conn", Conn: o.conn}
	case o.sas != "":
		return authSpec{Method: "sas", SAS: o.sas, Account: acct, Endpoint: endpoint}
	case o.key != "":
		return authSpec{Method: "key", Key: o.key, Account: acct, Endpoint: endpoint}
	case o.method != "":
		return authSpec{Method: o.method, Tenant: o.tenant, ClientID: o.clientID, Secret: os.Getenv("AZURE_CLIENT_SECRET"), CertPath: o.certPath}
	}
	return authSpec{}
}

// ---------- app ----------

func runApp(argv []string) error {
	o, args, usageFn, err := parseArgs(argv)
	if err != nil {
		return err
	}
	if o.showVersion {
		fmt.Println("Wastegate", version)
		return nil
	}
	if len(args) > 1 {
		usageFn()
		return errUsage
	}
	var t *target
	if len(args) == 1 && o.conn == "" {
		tg, err := parseTarget(args[0])
		if err != nil {
			return err
		}
		t = &tg
	}
	go removeStaleIndexes()
	a := newApp(loadConfig(), o.jobs, o.topFiles, o.maxNodes)
	a.readOnly = o.readOnly
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", o.port))
	if err != nil {
		return err
	}
	a.addr = ln.Addr().String()
	link := "http://" + a.addr + "/?t=" + a.token
	fmt.Fprintf(os.Stderr, "Wastegate %s is running. Open it here:\n  %s\nPress Ctrl+C to quit.\n", version, link)

	spec := specFrom(o, t)
	if spec.Method == "" && detectTools()["cli"] {
		spec = authSpec{Method: "cli", Tenant: o.tenant}
	}
	if spec.Method != "" {
		if err := a.signin(spec); err != nil {
			fmt.Fprintln(os.Stderr, "sign-in:", err)
		}
	}
	if t != nil || (o.conn != "" && len(args) == 1) {
		req := connectReq{Include: o.include}
		if t != nil {
			req.Account, req.Container, req.Prefix = t.account, t.container, strings.TrimSuffix(t.prefix, "/")
		} else {
			req.Container, req.Prefix = splitPath(args[0])
		}
		go func() {
			for i := 0; i < 600; i++ { // wait for an interactive sign-in
				a.mu.RLock()
				busy := a.signingIn
				a.mu.RUnlock()
				if !busy {
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
			if err := a.connect(req); err != nil {
				a.mu.Lock()
				a.scanErr = explain(err).Error()
				a.mu.Unlock()
				a.hub.send(map[string]any{"type": "scan", "phase": "done", "error": explain(err).Error()})
			}
		}()
	}
	if !o.noOpen {
		openApp(link, o.browser)
		// Like a desktop app: quit a little after the last window closes.
		a.hub.onEmpty = func() {
			go func() {
				time.Sleep(20 * time.Second)
				if a.hub.count() == 0 && !a.jobs.running() {
					fmt.Fprintln(os.Stderr, "window closed: quitting")
					a.shutdown()
					os.Exit(0)
				}
			}()
		}
	}
	srv := &http.Server{Handler: a.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt)
		<-sig
		a.shutdown()
		os.Exit(0)
	}()
	return srv.Serve(ln)
}

// openApp opens the UI in a chromeless Edge or Chrome window when one is
// installed, otherwise in the default browser.
func openApp(link string, tab bool) {
	if !tab {
		var candidates []string
		switch runtime.GOOS {
		case "windows":
			for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LocalAppData"} {
				if d := os.Getenv(env); d != "" {
					candidates = append(candidates, filepath.Join(d, "Microsoft", "Edge", "Application", "msedge.exe"),
						filepath.Join(d, "Google", "Chrome", "Application", "chrome.exe"))
				}
			}
		case "darwin":
			candidates = []string{"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
		default:
			for _, b := range []string{"microsoft-edge", "google-chrome", "chromium", "chromium-browser"} {
				if p, err := exec.LookPath(b); err == nil {
					candidates = append(candidates, p)
				}
			}
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				if exec.Command(c, "--app="+link, "--window-size=1480,940").Start() == nil {
					return
				}
			}
		}
	}
	openFile(link)
}

func openFile(p string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", p)
	case "darwin":
		cmd = exec.Command("open", p)
	default:
		cmd = exec.Command("xdg-open", p)
	}
	_ = cmd.Start()
}

func lookPath(name string) (string, error) { return exec.LookPath(name) }

func cryptoRand(b []byte) { rand.Read(b) }

// ---------- report (no app) ----------

func runReport(argv []string) error {
	o, args, usageFn, err := parseArgs(argv)
	if err != nil {
		return err
	}
	if len(args) > 1 || (len(args) == 0 && o.conn == "" && !strings.Contains(o.sas, "://")) {
		usageFn()
		return errUsage
	}
	arg := ""
	if len(args) == 1 {
		arg = args[0]
	}
	var t target
	var auth policy.Policy
	sas := ""
	spec := authSpec{}
	if o.conn != "" {
		var key string
		if t, key, sas, err = parseConnString(o.conn); err != nil {
			return err
		}
		t.container, t.prefix = splitPath(arg)
		if key != "" {
			if auth, err = newSharedKeyPolicy(t.account, key); err != nil {
				return err
			}
		}
		spec.Method = "conn"
	} else {
		if arg != "" { // without one, a SAS URL names the account
			if t, err = parseTarget(arg); err != nil {
				return err
			}
		}
		spec = specFrom(o, &t)
		switch spec.Method {
		case "sas":
			var cont string
			var prefix string
			t.account, t.serviceURL, sas, cont, prefix, err = parseSAS(o.sas, t.account, t.serviceURL)
			if err != nil {
				return err
			}
			if t.container == "" { // a folder's SAS opens at its folder
				t.container, t.prefix = cont, firstNonEmpty(t.prefix, prefix)
			}
		case "key":
			if auth, err = newSharedKeyPolicy(t.account, o.key); err != nil {
				return err
			}
		default:
			if spec.Method == "" {
				spec.Method = "default"
				if detectTools()["cli"] {
					spec.Method = "cli"
				}
			}
			cred, err := newCredential(spec, func(msg, _, _ string) { fmt.Fprintln(os.Stderr, msg) })
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			_, err = cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{storageScope}})
			cancel()
			if err != nil {
				return fmt.Errorf("could not sign in (%s): %v", methodNames[spec.Method], firstLine(err.Error()))
			}
			auth = storageAuth(cred, "") // an account in another directory names it in its first reply
		}
	}
	include, err := parseInclude(o.include)
	if err != nil {
		return err
	}
	client := newBlobClient(t.account, t.serviceURL, sas, auth, o.jobs)
	conn := &connection{Account: t.account, Endpoint: t.serviceURL, Container: t.container, Prefix: t.prefix, Include: include, client: client}
	if h, err := client.accountInfo(context.Background()); err == nil {
		conn.SKU, conn.Kind, conn.HNS = h.Get("x-ms-sku-name"), h.Get("x-ms-account-kind"), h.Get("x-ms-is-hns-enabled") == "true"
	}
	a := newApp(loadConfig(), o.jobs, o.topFiles, o.maxNodes)
	a.spec = spec

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	sctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	started := time.Now()
	s := newScanner(client, include, o.topFiles, started.Unix(), cancel)
	fmt.Fprintf(os.Stderr, "Wastegate %s · %s · %s\n", version, t.account, methodNames[spec.Method])
	stopProgress := showProgress(s, started)
	res, err := a.scanAll(sctx, conn, s)
	stopProgress()
	if err != nil {
		return explain(err)
	}
	if res.partial {
		fmt.Fprintln(os.Stderr, "interrupted: writing a partial report")
	}
	res.started, res.seconds = started, time.Since(started).Seconds()
	out := o.out
	if out == "" {
		out = "wastegate-" + sanitize(res.scope) + "-" + started.Format("20060102-150405") + ".html"
	}
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	extra := map[string]any{"conn": conn, "diag": computeDiagnostics(res.root, res.idx, res.started)}
	if strings.HasSuffix(strings.ToLower(out), ".json") {
		bw := bufio.NewWriterSize(f, 1<<20)
		res.writeData(bw, o.maxNodes, extra)
		err = bw.Flush()
	} else {
		err = uiPage(newNonce(), true, func(b *bufio.Writer) { res.writeData(b, o.maxNodes, extra) })(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s in %s blobs, %s folders · %s requests in %s\n", fmtBytes(res.root.total.size),
		fmtInt(res.root.total.count), fmtInt(res.root.folders), fmtInt(res.reqs), time.Duration(res.seconds*float64(time.Second)).Round(10*time.Millisecond))
	if res.errs > 0 {
		fmt.Fprintf(os.Stderr, "%d folders could not be listed completely, e.g. %s\n", res.errs, res.errMsgs[0])
	}
	abs, _ := filepath.Abs(out)
	fmt.Fprintln(os.Stderr, "report:", abs)
	if !o.noOpen && strings.HasSuffix(strings.ToLower(out), ".html") {
		openFile(abs)
	}
	return nil
}

func showProgress(s *scanner, start time.Time) func() {
	fi, _ := os.Stderr.Stat()
	tty := fi != nil && fi.Mode()&os.ModeCharDevice != 0
	every := 200 * time.Millisecond
	if !tty {
		every = 5 * time.Second
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		width := 0
		for {
			select {
			case <-stop:
				if tty && width > 0 {
					fmt.Fprintf(os.Stderr, "\r%*s\r", width, "")
				}
				return
			case <-tick.C:
				el := time.Since(start)
				line := fmt.Sprintf("  %s blobs · %s folders · %s · %.0f req/s · %s",
					fmtInt(s.blobs.Load()), fmtInt(s.dirs.Load()), fmtBytes(s.bytes.Load()),
					float64(s.reqs.Load())/el.Seconds(), el.Round(time.Second))
				if tty {
					fmt.Fprintf(os.Stderr, "\r%s%*s", line, max(width-len(line), 0), "")
					width = len(line)
				} else {
					fmt.Fprintln(os.Stderr, line)
				}
			}
		}
	}()
	return func() { close(stop); <-done }
}

// ---------- targets ----------

var accountRe = regexp.MustCompile(`^[a-z0-9]{3,24}$`)

func parseTarget(arg string) (target, error) {
	var t target
	var rest string
	if strings.HasPrefix(arg, "https://") || strings.HasPrefix(arg, "http://") {
		u, err := url.Parse(arg)
		if err != nil {
			return t, err
		}
		host := u.Hostname()
		p := strings.TrimPrefix(u.Path, "/")
		if i := strings.IndexByte(host, '.'); i > 0 && net.ParseIP(host) == nil {
			t.account = host[:i]
			t.serviceURL = u.Scheme + "://" + u.Host + "/"
		} else { // emulator style: http://127.0.0.1:10000/<account>/...
			acct, after, _ := strings.Cut(p, "/")
			t.account = acct
			t.serviceURL = u.Scheme + "://" + u.Host + "/" + acct + "/"
			p = after
		}
		rest = p
	} else {
		acct, after, _ := strings.Cut(strings.Trim(arg, "/"), "/")
		if !accountRe.MatchString(acct) {
			return t, fmt.Errorf("%q is not a storage account name (3-24 lowercase letters and digits)", acct)
		}
		t.account = acct
		t.serviceURL = "https://" + acct + ".blob.core.windows.net/"
		rest = after
	}
	t.container, t.prefix = splitPath(rest)
	return t, nil
}

const azuriteKey = "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw=="

// parseConnString reads an account's endpoint and its key or SAS from a connection string.
func parseConnString(conn string) (t target, key, sas string, err error) {
	kv := map[string]string{}
	for _, part := range strings.Split(conn, ";") {
		if k, v, ok := strings.Cut(part, "="); ok {
			kv[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	if strings.EqualFold(kv["usedevelopmentstorage"], "true") { // the Azurite emulator
		kv["accountname"], kv["accountkey"] = "devstoreaccount1", azuriteKey
		kv["blobendpoint"] = "http://127.0.0.1:10000/devstoreaccount1"
	}
	t.account = kv["accountname"]
	if ep := kv["blobendpoint"]; ep != "" {
		t.serviceURL = strings.TrimSuffix(ep, "/") + "/"
		if t.account == "" {
			if u, perr := url.Parse(ep); perr == nil {
				t.account, _, _ = strings.Cut(u.Hostname(), ".")
			}
		}
	} else if t.account != "" {
		proto := firstNonEmpty(kv["defaultendpointsprotocol"], "https")
		suffix := firstNonEmpty(kv["endpointsuffix"], "core.windows.net")
		t.serviceURL = proto + "://" + t.account + ".blob." + suffix + "/"
	}
	if t.account == "" {
		return t, "", "", errors.New("connection string has no AccountName or BlobEndpoint")
	}
	key, sas = kv["accountkey"], kv["sharedaccesssignature"]
	if key == "" && sas == "" {
		return t, "", "", errors.New("connection string has no AccountKey or SharedAccessSignature")
	}
	return t, key, sas, nil
}

func splitPath(p string) (cont, prefix string) {
	cont, prefix, _ = strings.Cut(strings.Trim(p, "/"), "/")
	if prefix != "" {
		prefix = strings.TrimSuffix(prefix, "/") + "/"
	}
	return cont, prefix
}

// parseInclude validates --include and returns it as List Blobs' include= value.
func parseInclude(s string) (string, error) {
	var out []string
	for _, part := range strings.Split(strings.ToLower(s), ",") {
		switch part = strings.TrimSpace(part); part {
		case "":
		case "all":
			out = append(out, "versions", "snapshots", "deleted")
		case "versions", "snapshots", "deleted":
			out = append(out, part)
		default:
			return "", fmt.Errorf("unknown include value %q (use versions, snapshots, deleted or all)", part)
		}
	}
	return strings.Join(out, ","), nil
}

// explain turns common Azure failures into an actionable message.
func explain(err error) error {
	var re *azcore.ResponseError
	var dns *net.DNSError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &re):
		hint := ""
		switch {
		case re.ErrorCode == "AuthorizationPermissionMismatch":
			hint = "you're signed in but have no data role here: reading needs 'Storage Blob Data Reader', changing needs 'Storage Blob Data Contributor'"
		case re.ErrorCode == "KeyBasedAuthenticationNotPermitted":
			hint = "this account has shared-key access turned off: sign in with Microsoft Entra ID instead"
		case re.ErrorCode == "AuthorizationFailure":
			hint = "the account's firewall may not allow your IP address, or the SAS doesn't allow this"
		case re.ErrorCode == "AuthenticationFailed":
			hint = "the key or SAS was rejected: check that it's current and belongs to this account"
		case re.ErrorCode == "NoAuthenticationInformation":
			hint = "the request carried no valid sign-in: check the SAS token or key"
		case re.ErrorCode == "ContainerNotFound":
			hint = "check the container name"
		case re.StatusCode == 403:
			hint = "access denied: check the key, SAS or role assignment"
		}
		if hint != "" {
			return fmt.Errorf("%s: %s", shortErr(err), hint)
		}
		return errors.New(shortErr(err))
	case errors.As(err, &dns):
		return fmt.Errorf("can't reach %s: check the storage account name", dns.Name)
	}
	return err
}

func fmtBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	f := float64(n)
	for _, u := range []string{"KiB", "MiB", "GiB", "TiB", "PiB"} {
		f /= unit
		if f < unit || u == "PiB" {
			switch {
			case f < 10:
				return fmt.Sprintf("%.2f %s", f, u)
			case f < 100:
				return fmt.Sprintf("%.1f %s", f, u)
			}
			return fmt.Sprintf("%.0f %s", f, u)
		}
	}
	return ""
}

func fmtInt(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, s)
}

// envOn says whether an environment variable is set to turn something on.
func envOn(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
