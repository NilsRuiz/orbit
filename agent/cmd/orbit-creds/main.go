// orbit-creds issues the fleet's NATS credentials (ADR-0010).
//
//	orbit-creds init                         create the operator and account keys (once)
//	orbit-creds hub-config                   print the hub's auth config (public JWTs only)
//	orbit-creds node -node sat-1 -out FILE   write sat-1's credentials file
//	orbit-creds operator -out FILE           write orbit-operator's credentials file
//	orbit-creds tls-ca                       create the leaf CA (once, ADR-0016)
//	orbit-creds tls-ca-cert                  print the leaf CA's certificate (public)
//	orbit-creds tls-hub -san 10.10.0.2,orbit-hub -out-cert FILE -out-key FILE
//	                                         write the hub's leaf certificate and key
//
// Keys live in -keys (default $ORBIT_NATS_KEYS, else ~/.config/orbit/nats), readable by
// their owner only. Credentials files are secrets: they are written with mode 0600 and never
// printed.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/NilsRuiz/orbit/agent/internal/config"
	"github.com/NilsRuiz/orbit/agent/internal/leaftls"
	"github.com/NilsRuiz/orbit/agent/internal/natsauth"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "orbit-creds:", err)
		os.Exit(1)
	}
}

const usage = `usage:
  orbit-creds init     [-keys DIR]
  orbit-creds hub-config [-keys DIR]
  orbit-creds node     [-keys DIR] -node ID -out FILE
  orbit-creds operator [-keys DIR] -out FILE
  orbit-creds tls-ca   [-keys DIR]
  orbit-creds tls-ca-cert [-keys DIR]
  orbit-creds tls-hub  [-keys DIR] -san ADDR[,ADDR...] -out-cert FILE -out-key FILE`

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	keysDir := fs.String("keys", defaultKeysDir(), "directory of the operator and account keys")
	node := fs.String("node", "", "node ID (node)")
	out := fs.String("out", "", "credentials file to write (node, operator)")
	san := fs.String("san", "", "comma-separated addresses the satellites dial the hub at: IPs or DNS names (tls-hub)")
	outCert := fs.String("out-cert", "", "hub certificate file to write (tls-hub)")
	outKey := fs.String("out-key", "", "hub private key file to write (tls-hub)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	switch cmd {
	case "init":
		keys, err := natsauth.NewKeys()
		if err != nil {
			return err
		}
		if err := keys.Save(*keysDir); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "keys created in %s: keep them offline and backed up (ADR-0010)\n", *keysDir)
		return nil
	case "hub-config":
		keys, err := natsauth.Load(*keysDir)
		if err != nil {
			return err
		}
		cfg, err := keys.HubConfig()
		if err != nil {
			return err
		}
		_, err = fmt.Print(cfg) // public: operator and account JWTs
		return err
	case "node":
		if err := config.ValidateNodeID(*node); err != nil {
			return fmt.Errorf("-node: %w", err)
		}
		return writeCreds(*keysDir, *out, func(k natsauth.Keys) ([]byte, error) { return k.NodeCreds(*node) })
	case "operator":
		return writeCreds(*keysDir, *out, natsauth.Keys.OperatorCreds)
	case "tls-ca":
		ca, err := leaftls.NewCA(time.Now())
		if err != nil {
			return err
		}
		if err := ca.Save(*keysDir); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "leaf CA created in %s: keep it offline and backed up with the NATS keys (ADR-0016)\n", *keysDir)
		return nil
	case "tls-ca-cert":
		ca, err := leaftls.LoadCA(*keysDir)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(ca.CertPEM()) // public: every satellite trusts it
		return err
	case "tls-hub":
		if *outCert == "" || *outKey == "" {
			return errors.New("-out-cert and -out-key are required: a private key is never printed")
		}
		ca, err := leaftls.LoadCA(*keysDir)
		if err != nil {
			return err
		}
		certPEM, keyPEM, err := ca.IssueHub(strings.Split(*san, ","), time.Now())
		if err != nil {
			return err
		}
		if err := writePrivate(*outKey, keyPEM); err != nil {
			return err
		}
		return writePrivate(*outCert, certPEM)
	default:
		return fmt.Errorf("unknown command %q\n%s", cmd, usage)
	}
}

func writeCreds(keysDir, out string, issue func(natsauth.Keys) ([]byte, error)) error {
	if out == "" {
		return errors.New("-out is required: credentials are never printed")
	}
	keys, err := natsauth.Load(keysDir)
	if err != nil {
		return err
	}
	creds, err := issue(keys)
	if err != nil {
		return err
	}
	return writePrivate(out, creds)
}

// writePrivate writes data to a temporary file in out's directory, then renames it: a
// reader never sees a partial file, and the mode is 0600 from the start.
func writePrivate(out string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(out), ".orbit-creds-*")
	if err != nil {
		return fmt.Errorf("create %s: %w", out, err)
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), out) //nolint:gosec // -out is chosen by the administrator running the tool
}

func defaultKeysDir() string {
	if d := os.Getenv("ORBIT_NATS_KEYS"); d != "" {
		return d
	}
	if d, err := os.UserConfigDir(); err == nil {
		return filepath.Join(d, "orbit", "nats")
	}
	return ".orbit-nats"
}
