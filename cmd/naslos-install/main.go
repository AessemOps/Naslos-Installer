// Command naslos-install is the headless Naslos install engine.
//
// It provisions the Naslos node from a freshly-booted machine (the Talos ISO
// with the Naslos schematic) using a versioned install pack and
// streams progress as newline-delimited JSON on stdout. The Tauri desktop app
// bundles the same binary as a sidecar; running it headless makes the flow
// scriptable and testable (FR-INSTALL-12).
//
// This build implements the preflight + pack verification + machine-config
// rendering, the Talos lifecycle (apply-config, bootstrap, kubeconfig) and the
// cluster storage step (local-path provisioner + default StorageClass). The Helm
// install, admin + TOTP, resolver and recovery ZIP are the next increments and
// fail closed with a clear message.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	embeddedpack "github.com/AessemOps/Naslos-Installer/installpack"
	"github.com/AessemOps/Naslos-Installer/internal/archive"
	"github.com/AessemOps/Naslos-Installer/internal/bootstrap"
	"github.com/AessemOps/Naslos-Installer/internal/config"
	"github.com/AessemOps/Naslos-Installer/internal/discovery"
	"github.com/AessemOps/Naslos-Installer/internal/doctor"
	"github.com/AessemOps/Naslos-Installer/internal/event"
	"github.com/AessemOps/Naslos-Installer/internal/helm"
	"github.com/AessemOps/Naslos-Installer/internal/installpack"
	"github.com/AessemOps/Naslos-Installer/internal/k8s"
	"github.com/AessemOps/Naslos-Installer/internal/preflight"
	"github.com/AessemOps/Naslos-Installer/internal/resolver"
	"github.com/AessemOps/Naslos-Installer/internal/state"
	"github.com/AessemOps/Naslos-Installer/internal/talosclient"
	"github.com/AessemOps/Naslos-Installer/internal/talosconfig"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
)

// Version is set at build time with -ldflags.
var Version = "dev"

// Expected pack identity. A pack with a different Talos version or schematic is
// refused (FR-INSTALL-02); override at build time with -ldflags.
var (
	ExpectedTalosVersion = "v1.14.1"
	ExpectedSchematicID  = "4dd8e3a8b6203d3c14f049da8db4d3bb0d6d3e70c5e89dfcc1e709e81914f63c"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

type options struct {
	input              config.Input
	packDir            string
	stateDir           string
	outputDir          string
	nodeFingerprint    string
	recoveryPassphrase string
	decryptRecovery    string
	configFile         string
	writeConfig        string
	doctorPath         string
	discover           bool
	jsonProgress       bool
	dryRun             bool
	resume             bool
	installDisk        string
	confirmWipe        string
	listDisks          bool
	packInfo           bool
	reinstall          bool
}

type packInfoPayload struct {
	Version      string            `json:"version"`
	TalosVersion string            `json:"talosVersion"`
	SchematicID  string            `json:"schematicId"`
	ISOURL       string            `json:"isoUrl"`
	ISOUrls      map[string]string `json:"isoUrls,omitempty"`
	ISOSha256    string            `json:"isoSha256,omitempty"`
	Embedded     bool              `json:"embedded"`
}

func emitPackInfo(packDir string, stdout io.Writer) error {
	fallbackURL := fmt.Sprintf("https://factory.talos.dev/image/%s/%s/metal-amd64.iso", ExpectedSchematicID, ExpectedTalosVersion)
	info := packInfoPayload{
		Version:      Version,
		TalosVersion: ExpectedTalosVersion,
		SchematicID:  ExpectedSchematicID,
		ISOURL:       fallbackURL,
		ISOUrls:      map[string]string{"metal-amd64": fallbackURL},
		Embedded:     false,
	}
	if fsys, err := packFS(packDir); err == nil {
		if pack, err := installpack.Load(fsys, "", ""); err == nil {
			meta := pack.Metadata()
			if meta.NaslosVersion != "" {
				info.Version = meta.NaslosVersion
			}
			info.TalosVersion = meta.TalosVersion
			info.SchematicID = meta.SchematicID
			info.ISOURL = meta.ISOURL()
			if len(meta.ISOUrls) > 0 {
				info.ISOUrls = meta.ISOUrls
			} else if info.ISOURL != "" {
				info.ISOUrls = map[string]string{"metal-amd64": info.ISOURL}
			}
			info.ISOSha256 = meta.ISOSha256Hex()
			info.Embedded = packDir == ""
		}
	}
	raw, err := json.Marshal(info)
	if err != nil {
		return err
	}
	_, err = stdout.Write(append(raw, '\n'))
	return err
}

func run(args []string, stdout io.Writer) error {
	opts, err := parse(args)
	if err != nil {
		return err
	}
	if opts.packInfo {
		return emitPackInfo(opts.packDir, stdout)
	}
	if opts.discover {
		prefixes, err := discovery.LocalSubnets24()
		if err != nil {
			return fmt.Errorf("enumerating local subnets: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		nodes, err := discovery.Scan(ctx, discovery.CandidateIPs(prefixes), 750*time.Millisecond)
		if err != nil {
			return fmt.Errorf("scanning local subnets: %w", err)
		}
		raw, err := json.Marshal(struct {
			Subnets []string         `json:"subnets"`
			Nodes   []discovery.Node `json:"nodes"`
		}{Subnets: prefixes, Nodes: nodes})
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(raw, '\n'))
		return err
	}
	if opts.doctorPath != "" {
		rep, err := doctor.Inspect(opts.doctorPath, opts.recoveryPassphrase)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(rep)
		if err != nil {
			return err
		}
		if _, err := stdout.Write(append(raw, '\n')); err != nil {
			return err
		}
		if !rep.Valid {
			return errors.New("recovery archive failed doctor checks")
		}
		return nil
	}
	if opts.writeConfig != "" {
		if err := opts.input.Validate(); err != nil {
			return err
		}
		raw, err := json.MarshalIndent(opts.input, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(opts.writeConfig, append(raw, '\n'), 0o600); err != nil {
			return fmt.Errorf("writing config file %s: %w", opts.writeConfig, err)
		}
		_, err = fmt.Fprintf(stdout, "wrote install config to %s\n", opts.writeConfig)
		return err
	}
	if opts.decryptRecovery != "" {
		pass := opts.recoveryPassphrase
		if pass == "" {
			return errors.New("--decrypt-recovery requires NASLOS_RECOVERY_PASSPHRASE")
		}
		outPath := strings.TrimSuffix(opts.decryptRecovery, ".enc")
		if outPath == opts.decryptRecovery {
			outPath = opts.decryptRecovery + ".zip"
		}
		if opts.outputDir != "" {
			if err := os.MkdirAll(opts.outputDir, 0o700); err != nil {
				return fmt.Errorf("creating output directory %s: %w", opts.outputDir, err)
			}
			outPath = filepath.Join(opts.outputDir, filepath.Base(outPath))
		}
		if err := archive.DecryptFile(opts.decryptRecovery, outPath, pass); err != nil {
			return err
		}
		_, err := fmt.Fprintf(stdout, "decrypted recovery archive to %s\n", outPath)
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	em := event.New(stdout)
	if !opts.jsonProgress {
		em = event.NewHuman(stdout)
	}
	emDone := func(msg string) error { return em.Done(msg) }

	if opts.listDisks {
		if ip := net.ParseIP(opts.input.NodeIP); ip == nil || ip.To4() == nil {
			return em.Fail("config", "invalid node IP", fmt.Sprintf("%q is not a valid IPv4 address", opts.input.NodeIP))
		}
		probe, err := talosclient.Dial(ctx, opts.input.NodeIP)
		if err != nil {
			return em.Fail("disks", "cannot open the Talos API", err.Error())
		}
		defer probe.Close()
		disks, err := probe.Disks(ctx)
		if err != nil {
			return em.Fail("disks", "cannot list the node's disks", err.Error())
		}
		if len(disks) == 0 {
			return em.Fail("disks", "the node reported no disks", "check that the node booted from the Talos ISO")
		}
		payload, err := json.Marshal(disks)
		if err != nil {
			return em.Fail("disks", "cannot encode the disk list", err.Error())
		}
		var lines []string
		for _, d := range disks {
			note := ""
			if d.Readonly || d.CDROM {
				note = " (not a candidate)"
			}
			lines = append(lines, fmt.Sprintf("%s  %d bytes  %s%s", d.Device, d.Size, d.Model, note))
		}
		data := map[string]string{"disks": string(payload)}
		if fp, fpErr := talosclient.ProbeMaintenanceFingerprint(ctx, opts.input.NodeIP); fpErr == nil {
			data["fingerprint"] = fp
		}
		if err := em.ProgressData("disks", event.Running, 1,
			"Disks: "+strings.Join(lines, "; "), data); err != nil {
			return err
		}
		return emDone("choose a disk with --install-disk and re-run")
	}
	if err := opts.input.Validate(); err != nil {
		return em.Fail("config", "invalid install inputs", err.Error())
	}
	if err := validateInstallDisk(opts.installDisk); err != nil {
		return em.Fail("config", "invalid install disk", err.Error())
	}
	if opts.confirmWipe != "" && opts.confirmWipe != opts.installDisk {
		return em.Fail("config", "wipe confirmation does not match",
			fmt.Sprintf("--confirm-wipe %q must equal --install-disk %q", opts.confirmWipe, opts.installDisk))
	}
	if !opts.dryRun && opts.confirmWipe == "" {
		return em.Fail("config", "the install disk is not confirmed",
			"re-run with --confirm-wipe="+opts.installDisk+" once you have checked the device")
	}
	if err := em.Step("config", "Inputs validated", 5); err != nil {
		return err
	}

	// --- milestone 2: load + verify the pack, persist state ---
	fsys, err := packFS(opts.packDir)
	if err != nil {
		return em.Fail("pack", "cannot open install pack", err.Error())
	}
	pack, err := installpack.Load(fsys, ExpectedTalosVersion, ExpectedSchematicID)
	if err != nil {
		return em.Fail("pack", "install pack rejected", err.Error())
	}
	if err := pack.Verify(); err != nil {
		return em.Fail("pack", "install pack checksum verification failed", err.Error())
	}
	if err := em.Step("pack", "Install pack verified ("+pack.Metadata().NaslosVersion+")", 10); err != nil {
		return err
	}

	unlock, err := state.Lock(opts.stateDir)
	if err != nil {
		return em.Fail("state", "another installer is running", err.Error())
	}
	defer unlock()

	if err := ctx.Err(); err != nil {
		return em.Fail("state", "install cancelled", err.Error())
	}

	// Archive under the lock so two engines cannot move the same files.
	if opts.reinstall {
		if opts.resume {
			return em.Fail("state", "--reinstall and --resume are mutually exclusive", "")
		}
		backup, err := state.Archive(opts.stateDir)
		if err != nil {
			return em.Fail("state", "cannot move the existing state aside", err.Error())
		}
		if backup != "" {
			if err := em.Progress("state", event.Running, 3,
				"Saved state moved to "+backup); err != nil {
				return err
			}
		}
	}

	statePath := filepath.Join(opts.stateDir, "state.json")
	st, err := state.Load(statePath)
	if err != nil {
		return em.Fail("state", "cannot read install state", err.Error())
	}
	if opts.resume && st == nil {
		return em.Fail("state", "cannot resume", "--resume needs a state file from the interrupted install")
	}
	if st == nil {
		st = state.New(opts.input, pack.Metadata().NaslosVersion)
	} else if st.Input.NodeIP != opts.input.NodeIP {
		return em.Fail("state", "existing state targets a different node",
			fmt.Sprintf("state node %s, requested %s", st.Input.NodeIP, opts.input.NodeIP))
	} else {
		// A re-run must not keep the first run's domain/name/password.
		st.Input = opts.input
	}
	// The password is only needed when the admin step is still pending. A
	// resume after that step (the bootstrap path from 0.2.x, or a CLI upgrade)
	// must not require a throwaway value.
	if !opts.dryRun && !st.StepDone("admin") && opts.input.AdminPassword == "" {
		return em.Fail("admin", "the administrator password is required",
			"pass --admin-password-stdin or set NASLOS_ADMIN_PASSWORD")
	}
	st.SetStep("pack", state.Done, pack.Metadata().NaslosVersion)
	if err := st.Save(statePath); err != nil {
		return em.Fail("state", "cannot persist install state", err.Error())
	}

	// --- milestone 1: node reachability (skipped in dry-run) ---
	if opts.dryRun {
		if err := em.Step("preflight", "dry-run: skipping node probe", 20); err != nil {
			return err
		}
	} else {
		nodeState, err := preflight.CheckContext(ctx, opts.input.NodeIP, preflightTimeout)
		if err != nil {
			return em.Fail("preflight", "node is not reachable", err.Error())
		}
		if nodeState == preflight.Installed {
			if !opts.resume {
				// :6443 answering is not proof of a Talos node. Confirm the
				// Talos API answers before refusing; otherwise a stray
				// listener would permanently look like "already installed".
				probe, probeErr := talosclient.Dial(ctx, opts.input.NodeIP)
				if probeErr != nil {
					return em.Fail("preflight",
						"something answers on :6443 but the Talos API does not",
						"refusing to guess whether this node is installed: "+probeErr.Error())
				}
				callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				_, versionErr := probe.Version(callCtx)
				cancel()
				_ = probe.Close()
				if versionErr != nil {
					return em.Fail("preflight",
						"something answers on :6443 but it is not the Talos API",
						versionErr.Error())
				}
				return em.Fail("preflight", "node looks already installed",
					"kube-apiserver answered on :6443 and the Talos API confirms an installed node; pass --resume with the state file")
			}
			// Prove the persisted talosconfig still controls this node before
			// touching it. A mismatched or re-keyed node must not be adopted.
			tcBytes, readErr := os.ReadFile(filepath.Join(opts.stateDir, "talosconfig"))
			if readErr != nil {
				return em.Fail("preflight", "cannot read the persisted talosconfig", readErr.Error())
			}
			persisted, cfgErr := clientconfig.FromBytes(tcBytes)
			if cfgErr != nil {
				return em.Fail("preflight", "cannot parse the persisted talosconfig", cfgErr.Error())
			}
			probe, dialErr := talosclient.DialAuthenticated(ctx, persisted)
			if dialErr != nil {
				return em.Fail("preflight", "the persisted talosconfig cannot reach the node", dialErr.Error())
			}
			defer probe.Close()
			if waitErr := talosclient.WaitForAPI(ctx, probe, time.Minute); waitErr != nil {
				return em.Fail("preflight", "the installed node did not answer with the persisted config", waitErr.Error())
			}
		} else if err := resumeDecision(opts.resume, st, nodeState); err != nil {
			return em.Fail("preflight", "cannot continue with this state", err.Error())
		}
		st.SetStep("preflight", state.Done, string(nodeState))
		if err := st.Save(statePath); err != nil {
			return em.Fail("state", "cannot persist install state", err.Error())
		}
		if nodeState == preflight.Installed {
			if err := em.Step("preflight", "Node is installed; resuming with the existing state", 20); err != nil {
				return err
			}
		} else {
			if err := em.Step("preflight", "Node is in maintenance mode", 20); err != nil {
				return err
			}
		}
	}

	// --- milestone 2 (continued): render machine config ---
	subnet, err := opts.input.Subnet24()
	if err != nil {
		return em.Fail("machine-config", "cannot derive the node subnet", err.Error())
	}
	// Name the actual link: eth0 is only correct on the VM. A hardcoded eth0 on
	// hardware with predictable names (ens3, enp…) leaves etcd without an
	// advertised address and the install dies at the bootstrap step.
	interfaceName := "eth0"
	if !opts.dryRun && !st.StepDone("bootstrap") {
		maintenance, err := talosclient.Dial(ctx, opts.input.NodeIP)
		if err != nil {
			return em.Fail("machine-config", "cannot open the Talos API to detect the network interface", err.Error())
		}
		callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		interfaceName, err = maintenance.Interface(callCtx, opts.input.NodeIP)
		cancel()
		_ = maintenance.Close()
		if err != nil {
			return em.Fail("machine-config", "cannot determine the node's network interface", err.Error())
		}
	}
	rendered, err := pack.RenderMachineConfig(map[string]string{
		"NODE_SUBNET":  subnet,
		"INSTALL_DISK": opts.installDisk,
		"INTERFACE":    interfaceName,
	})
	if err != nil {
		return em.Fail("machine-config", "cannot render the machine config", err.Error())
	}
	if opts.input.StaticCIDR != "" {
		staticPatch, err := talosconfig.StaticNetworkPatch(
			interfaceName,
			opts.input.StaticCIDR,
			opts.input.Gateway,
			opts.input.DNSServers,
			opts.input.NTPServers,
		)
		if err != nil {
			return em.Fail("machine-config", "cannot build static network patch", err.Error())
		}
		rendered = append(rendered, []byte("\n---\n")...)
		rendered = append(rendered, staticPatch...)
	} else if len(opts.input.DNSServers) > 0 || len(opts.input.NTPServers) > 0 {
		netOptsPatch, err := talosconfig.NetworkOptionsPatch(opts.input.DNSServers, opts.input.NTPServers)
		if err != nil {
			return em.Fail("machine-config", "cannot build network options patch", err.Error())
		}
		rendered = append(rendered, []byte("\n---\n")...)
		rendered = append(rendered, netOptsPatch...)
	}
	mcPath := filepath.Join(opts.stateDir, "machine-config.yaml")
	if err := os.MkdirAll(opts.stateDir, 0o700); err != nil {
		return em.Fail("machine-config", "cannot create the state directory", err.Error())
	}
	if err := os.WriteFile(mcPath, rendered, 0o600); err != nil {
		return em.Fail("machine-config", "cannot write the machine config", err.Error())
	}
	st.SetStep("machine-config", state.Done, mcPath)
	if err := st.Save(statePath); err != nil {
		return em.Fail("state", "cannot persist install state", err.Error())
	}
	if err := em.Step("machine-config", "Machine config rendered", 25); err != nil {
		return err
	}

	// --- milestone 2 (continued): Talos PKI + control-plane config ---
	// The secrets bundle is persisted and reused, so a resume never re-keys an
	// installed node (FR-INSTALL-09).
	secretsPath := filepath.Join(opts.stateDir, "talos-secrets.json")
	bundle, reused, err := talosconfig.LoadOrCreateBundle(secretsPath, pack.Metadata().TalosVersion)
	if err != nil {
		return em.Fail("talos-config", "cannot prepare the Talos PKI", err.Error())
	}
	gen, err := talosconfig.Generate(talosconfig.Inputs{
		ClusterName:       "naslos",
		NodeIP:            opts.input.NodeIP,
		TalosVersion:      pack.Metadata().TalosVersion,
		KubernetesVersion: pack.Metadata().KubernetesVersion,
		InstallDisk:       opts.installDisk,
	}, rendered, bundle)
	if err != nil {
		return em.Fail("talos-config", "cannot generate the Talos config", err.Error())
	}
	cpPath := filepath.Join(opts.stateDir, "controlplane.yaml")
	tcPath := filepath.Join(opts.stateDir, "talosconfig")
	if err := os.WriteFile(cpPath, gen.ControlPlane, 0o600); err != nil {
		return em.Fail("talos-config", "cannot write controlplane.yaml", err.Error())
	}
	if err := os.WriteFile(tcPath, gen.Talosconfig, 0o600); err != nil {
		return em.Fail("talos-config", "cannot write talosconfig", err.Error())
	}
	msg := "Talos config generated"
	if reused {
		msg = "Talos config generated (reused existing PKI)"
	}
	st.SetStep("talos-config", state.Done, msg)
	if err := st.Save(statePath); err != nil {
		return em.Fail("state", "cannot persist install state", err.Error())
	}
	if err := em.Step("talos-config", msg, 35); err != nil {
		return err
	}

	if opts.dryRun {
		return emDone(fmt.Sprintf("dry-run complete for %s (pack %s; controlplane %s)",
			opts.input.NodeIP, pack.Metadata().NaslosVersion, cpPath))
	}

	// --- milestone 3: apply the config, bootstrap etcd, fetch kubeconfig ---
	// A cancelled context (Ctrl-C/SIGTERM) aborts the RPC in flight instead of
	// leaving a half-applied install running detached.

	kubeconfigPath := filepath.Join(opts.stateDir, "kubeconfig")
	// `kc` is filled either by the install below or by the persisted file on
	// resume.
	var kc []byte
	if st.StepDone("bootstrap") {
		kc, err = os.ReadFile(kubeconfigPath)
		if err != nil {
			return em.Fail("resume", "state says the node is bootstrapped but kubeconfig is missing", err.Error())
		}
		if err := em.Step("talos-install", "Node is already installed; reusing the kubeconfig", 60); err != nil {
			return err
		}
	} else {
		// Fast-fail fingerprint check before WaitForAPI so a mismatch surfaces
		// immediately instead of timing out, AND pin the same fingerprint on
		// the gRPC TLS handshake carrying generated root CAs/secrets.
		if opts.nodeFingerprint != "" {
			actualFP, fpErr := talosclient.ProbeMaintenanceFingerprint(ctx, opts.input.NodeIP)
			if fpErr != nil {
				return em.Fail("talos-install", "cannot verify the node's maintenance TLS fingerprint", fpErr.Error())
			}
			if err := talosclient.VerifyFingerprint(actualFP, opts.nodeFingerprint); err != nil {
				return em.Fail("talos-install", "node maintenance TLS fingerprint mismatch", err.Error())
			}
		}

		maintenance, err := talosclient.DialPinned(ctx, opts.input.NodeIP, opts.nodeFingerprint)
		if err != nil {
			return em.Fail("talos-install", "cannot open the Talos API", err.Error())
		}
		defer maintenance.Close()

		if err := em.Step("talos-install", "Waiting for the installer API", 40); err != nil {
			return err
		}
		if err := talosclient.WaitForAPI(ctx, maintenance, 2*time.Minute); err != nil {
			return em.Fail("talos-install", "the node did not answer on the Talos API", err.Error())
		}

		// Verify --install-disk exists as a writable whole disk on the target
		// node before applying the machine config (fail closed on error or
		// empty disk list).
		diskCtx, diskCancel := context.WithTimeout(ctx, 15*time.Second)
		nodeDisks, diskErr := maintenance.Disks(diskCtx)
		diskCancel()
		if diskErr != nil {
			return em.Fail("talos-install", "cannot verify install disk on node", diskErr.Error())
		}
		if err := talosclient.VerifyInstallDisk(nodeDisks, opts.installDisk); err != nil {
			return em.Fail("talos-install", "install disk verification failed", err.Error())
		}

		if err := em.Step("talos-install", "Applying the machine configuration", 45); err != nil {
			return err
		}
		if err := maintenance.Apply(ctx, gen.ControlPlane); err != nil {
			return em.Fail("talos-install", "apply-config failed", err.Error())
		}

		// The node installs to disk and reboots; the maintenance client can no
		// longer authenticate, so switch to the generated talosconfig.
		tcCfg, err := clientconfig.FromBytes(gen.Talosconfig)
		if err != nil {
			return em.Fail("talos-install", "cannot read the generated talosconfig", err.Error())
		}
		api, err := talosclient.DialAuthenticated(ctx, tcCfg)
		if err != nil {
			return em.Fail("talos-install", "cannot open the authenticated Talos API", err.Error())
		}
		defer api.Close()

		if err := em.Step("talos-install", "Node is installing; waiting for the API", 50); err != nil {
			return err
		}
		if err := talosclient.WaitForAPI(ctx, api, 25*time.Minute); err != nil {
			return em.Fail("talos-install", "the installed node did not come back", err.Error())
		}

		if err := em.Step("bootstrap", "Bootstrapping etcd", 60); err != nil {
			return err
		}
		if err := talosclient.Bootstrap(ctx, api); err != nil {
			return em.Fail("bootstrap", "bootstrap failed", err.Error())
		}
		if err := em.Step("bootstrap", "Waiting for the control plane", 65); err != nil {
			return err
		}
		if err := talosclient.WaitForServices(ctx, api, 5*time.Minute, "etcd", "kubelet"); err != nil {
			return em.Fail("bootstrap", "the control plane did not become ready", err.Error())
		}

		kc, err = api.Kubeconfig(ctx)
		if err != nil {
			return em.Fail("kubeconfig", "cannot fetch the kubeconfig", err.Error())
		}
		if err := os.WriteFile(kubeconfigPath, kc, 0o600); err != nil {
			return em.Fail("kubeconfig", "cannot write kubeconfig", err.Error())
		}
		st.SetStep("bootstrap", state.Done, "etcd bootstrapped")
		if err := st.Save(statePath); err != nil {
			return em.Fail("state", "cannot persist install state", err.Error())
		}
		if err := em.Step("kubeconfig", "Fetched kubeconfig", 70); err != nil {
			return err
		}
	}

	// --- milestone 4: CNI readiness + cluster storage (local-path) ---
	// The node bootstraps with Flannel disabled and Cilium applied as a Talos
	// inline manifest, so no pod can be scheduled until its DaemonSet is ready.
	// The kubeconfig is already in memory; build the Kubernetes client from it.
	cluster, err := k8s.NewFromKubeconfig(kc)
	if err != nil {
		return em.Fail("storage", "cannot open the Kubernetes API", err.Error())
	}
	if st.StepDone("storage") {
		if err := em.Step("storage", "Cluster storage is already configured", 80); err != nil {
			return err
		}
	} else {
		if err := em.Step("cni", "Waiting for the CNI (Cilium)", 72); err != nil {
			return err
		}
		if err := cluster.WaitForDaemonSet(ctx, "kube-system", "cilium", 5*time.Minute); err != nil {
			return em.Fail("cni", "the CNI did not become ready", err.Error())
		}

		if err := em.Step("storage", "Applying the local-path storage provisioner", 75); err != nil {
			return err
		}
		localPath, err := pack.ReadFile("manifests/local-path-v0.0.26.yaml")
		if err != nil {
			return em.Fail("storage", "install pack has no local-path manifest", err.Error())
		}
		if err := cluster.Apply(ctx, localPath, k8s.FieldManager); err != nil {
			return em.Fail("storage", "cannot apply the local-path manifest", err.Error())
		}
		// The provisioner's helper pod mounts hostPath volumes, which the default
		// "baseline" PodSecurity profile refuses (mirrors scripts/deploy-vm.sh).
		if err := cluster.LabelNamespace(ctx, "local-path-storage", map[string]string{
			"pod-security.kubernetes.io/enforce":         "privileged",
			"pod-security.kubernetes.io/enforce-version": "latest",
		}); err != nil {
			return em.Fail("storage", "cannot relax PodSecurity on the local-path namespace", err.Error())
		}
		if err := cluster.SetDefaultStorageClass(ctx, "local-path"); err != nil {
			return em.Fail("storage", "cannot make local-path the default StorageClass", err.Error())
		}
		if err := cluster.WaitForDeployment(ctx, "local-path-storage", "local-path-provisioner", 2*time.Minute); err != nil {
			return em.Fail("storage", "the local-path provisioner did not become ready", err.Error())
		}
		st.SetStep("storage", state.Done, "local-path applied and set as default")
		if err := st.Save(statePath); err != nil {
			return em.Fail("state", "cannot persist install state", err.Error())
		}
		if err := em.Step("storage", "Cluster storage ready", 80); err != nil {
			return err
		}
	}

	// --- milestone 4b: cert-manager + the OVH DNS-01 webhook ---
	// Runs before the Naslos release: its installer profile enables the webhook
	// RBAC, and the Domains page gates certificate issuance on the CRDs.
	if st.StepDone(certManagerStep) {
		if err := em.Step(certManagerStep, "The certificate stack is already installed", 81); err != nil {
			return err
		}
	} else if err := installCertManager(ctx, em, pack, cluster, kubeconfigPath, statePath, st); err != nil {
		return err
	}

	// --- milestone 5: deploy Naslos from the pack's chart ---
	// The API pod mounts the naslos-talosconfig Secret, and the chart has no
	// template for it, so the engine pre-creates the namespace and the Secret
	// (from the generated talosconfig, endpoints filled) before Helm runs.
	needsHelm := !st.StepDone("helm")
	if !needsHelm {
		deployed, versionErr := helm.DeployedVersion(kubeconfigPath, "naslos", "naslos")
		switch {
		case versionErr != nil:
			// Keep the old behavior (skip) but surface why convergence could
			// not be proven; the operator can still force it with --reinstall.
			if err := em.Progress("helm", event.Running, 88,
				"Could not read the deployed chart version: "+versionErr.Error()); err != nil {
				return err
			}
		case installpack.ChartVersionLess(deployed, pack.Metadata().ChartVersion):
			needsHelm = true
			if err := em.Progress("helm", event.Running, 82,
				"Converging the release from chart "+deployed+" to "+pack.Metadata().ChartVersion); err != nil {
				return err
			}
		}
	}
	if needsHelm {
		if err := em.Step("helm", "Deploying Naslos", 82); err != nil {
			return err
		}
		chartTmp, err := os.MkdirTemp("", "naslos-chart-")
		if err != nil {
			return em.Fail("helm", "cannot create a temp dir for the chart", err.Error())
		}
		defer os.RemoveAll(chartTmp)
		if err := pack.Extract(chartTmp); err != nil {
			return em.Fail("helm", "cannot extract the install pack", err.Error())
		}

		if err := cluster.EnsureNamespace(ctx, "naslos", map[string]string{
			"pod-security.kubernetes.io/enforce":         "privileged",
			"pod-security.kubernetes.io/enforce-version": "latest",
		}); err != nil {
			return em.Fail("helm", "cannot create the naslos namespace", err.Error())
		}
		if err := cluster.UpsertSecret(ctx, "naslos", "naslos-talosconfig",
			map[string][]byte{"talosconfig": gen.Talosconfig}, nil); err != nil {
			return em.Fail("helm", "cannot write the naslos-talosconfig Secret", err.Error())
		}

		chartDir := filepath.Join(chartTmp, "charts", "naslos")
		overrides := helm.Overrides(
			opts.input.NormalizedDomain(),
			opts.input.ShortName(),
			subnet,
			"naslos-talosconfig",
		)
		// The Helm SDK honours ctx; without a deadline a hung API call would stall
		// the install forever (the wait loops below have their own timeouts).
		helmCtx, helmCancel := context.WithTimeout(ctx, 20*time.Minute)
		defer helmCancel()
		if err := helm.Install(helmCtx, helm.Options{
			KubeconfigPath: kubeconfigPath,
			ChartDir:       chartDir,
			Release:        "naslos",
			Namespace:      "naslos",
			ValueFiles: []string{
				filepath.Join(chartDir, "values.yaml"),
				filepath.Join(chartDir, "values-installer.yaml"),
			},
			Overrides: overrides,
			Timeout:   10 * time.Minute,
		}); err != nil {
			return em.Fail("helm", "the Naslos chart install failed", err.Error())
		}
		// Helm does not wait (see internal/helm), so wait for the core workloads.
		if err := cluster.WaitForStatefulSet(ctx, "naslos", "naslos-openldap", 5*time.Minute); err != nil {
			return em.Fail("helm", "OpenLDAP did not become ready", err.Error())
		}
		if err := cluster.WaitForStatefulSet(ctx, "naslos", "naslos-authelia", 5*time.Minute); err != nil {
			return em.Fail("helm", "Authelia did not become ready", err.Error())
		}
		if err := cluster.WaitForDeployment(ctx, "naslos", "naslos-api", 5*time.Minute); err != nil {
			return em.Fail("helm", "the API did not become ready", err.Error())
		}
		if err := cluster.WaitForDeployment(ctx, "naslos", "naslos-ui", 5*time.Minute); err != nil {
			return em.Fail("helm", "the UI did not become ready", err.Error())
		}
		st.SetStep("helm", state.Done, "Naslos deployed")
		if err := st.Save(statePath); err != nil {
			return em.Fail("state", "cannot persist install state", err.Error())
		}
		if err := em.Step("helm", "Naslos deployed", 88); err != nil {
			return err
		}
	} else if err := em.Step("helm", "Naslos is already deployed", 88); err != nil {
		return err
	}

	// --- milestone 6: first administrator + TOTP ---
	if st.StepDone("admin") {
		if err := em.Step("admin", "Administrator already exists", 91); err != nil {
			return err
		}
	} else {
		if err := em.Step("admin", "Creating the administrator", 90); err != nil {
			return err
		}
		proxySecret, err := cluster.SecretValue(ctx, "naslos", "naslos-proxy", "secret")
		if err != nil {
			return em.Fail("admin", "cannot read the naslos-proxy secret", err.Error())
		}
		terminalPod, err := cluster.PodForDeployment(ctx, "naslos-privileged", "naslos-terminal")
		if err != nil {
			return em.Fail("admin", "cannot find the terminal pod", err.Error())
		}
		if err := bootstrap.CreateAdmin(ctx, cluster, bootstrap.AdminOptions{
			UID:               opts.input.AdminUser,
			Domain:            opts.input.NormalizedDomain(),
			Password:          opts.input.AdminPassword,
			ProxySecret:       proxySecret,
			TerminalNamespace: "naslos-privileged",
			TerminalPod:       terminalPod,
			TerminalContainer: "shell",
			APIURL:            "http://naslos-api.naslos.svc.cluster.local:8080",
		}); err != nil {
			return em.Fail("admin", "cannot create the administrator", err.Error())
		}
		st.SetStep("admin", state.Done, "administrator created")
		if err := st.Save(statePath); err != nil {
			return em.Fail("state", "cannot persist install state", err.Error())
		}
		if err := em.Step("admin", "Administrator created", 91); err != nil {
			return err
		}
	}

	if st.StepDone("totp") {
		if err := em.Step("totp", "The two-factor device already exists", 94); err != nil {
			return err
		}
	} else {
		if err := em.Step("totp", "Generating the two-factor device", 92); err != nil {
			return err
		}
		otp, err := bootstrap.GenerateTOTP(ctx, cluster, "naslos", "naslos-authelia-0", "authelia",
			opts.input.AdminUser, opts.input.NormalizedDomain())
		if err != nil {
			return em.Fail("totp", "cannot generate the TOTP device", err.Error())
		}
		st.SetStep("totp", state.Done, "TOTP device generated")
		if err := st.Save(statePath); err != nil {
			return em.Fail("state", "cannot persist install state", err.Error())
		}
		// The shell reads this machine-readable payload (contract §5).
		if err := em.ProgressData("totp", event.Running, 94, "Scan this code with your authenticator",
			map[string]string{"otpauth": otp.URI, "secret": otp.Secret}); err != nil {
			return err
		}
	}

	// --- milestone 7: local name + recovery ZIP ---
	hostsLine := resolver.Line(opts.input.NodeIP, opts.input.NormalizedDomain())
	if err := em.Step("resolver", "Adding the local hosts entry", 95); err != nil {
		return err
	}
	switch {
	case !opts.input.AddResolver:
		if err := em.ProgressData("resolver", event.Running, 96,
			"Add this to your hosts file (or DNS): "+hostsLine,
			map[string]string{"hostsLine": hostsLine, "hostsApplied": "false"}); err != nil {
			return err
		}
	case resolver.Install(resolver.DefaultHostsPath(), opts.input.NodeIP, opts.input.NormalizedDomain()) != nil:
		// Best effort: the fallback line is always shown.
		if err := em.ProgressData("resolver", event.Running, 96,
			"Could not edit the hosts file; add this line manually: "+hostsLine,
			map[string]string{"hostsLine": hostsLine, "hostsApplied": "false"}); err != nil {
			return err
		}
	default:
		if err := em.ProgressData("resolver", event.Running, 96, "Added the hosts entry: "+hostsLine,
			map[string]string{"hostsLine": hostsLine, "hostsApplied": "true"}); err != nil {
			return err
		}
	}
	st.SetStep("resolver", state.Done, hostsLine)

	if err := em.Step("archive", "Writing the recovery ZIP", 97); err != nil {
		return err
	}
	outDir := strings.TrimSpace(opts.outputDir)
	if outDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			outDir = opts.stateDir
		} else if downloads := filepath.Join(home, "Downloads"); dirExists(downloads) {
			outDir = downloads
		} else {
			outDir = opts.stateDir
		}
	}
	zipPath, err := archive.Build(archive.Options{
		Dir:           outDir,
		StateDir:      opts.stateDir,
		Domain:        opts.input.NormalizedDomain(),
		AdminUser:     opts.input.AdminUser,
		LoginURL:      opts.input.AutheliaURL(),
		NaslosVersion: pack.Metadata().NaslosVersion,
		TalosVersion:  pack.Metadata().TalosVersion,
		SchematicID:   pack.Metadata().SchematicID,
		ISOURL:        pack.Metadata().ISOURL(),
		Passphrase:    opts.recoveryPassphrase,
		ReadMember:    pack.ReadFile,
	})
	if err != nil {
		return em.Fail("archive", "cannot write the recovery ZIP", err.Error())
	}
	st.SetStep("archive", state.Done, zipPath)
	if err := st.Save(statePath); err != nil {
		return em.Fail("state", "cannot persist install state", err.Error())
	}
	if err := em.ProgressData("archive", event.Running, 98, "Recovery ZIP written",
		map[string]string{"path": zipPath}); err != nil {
		return err
	}

	loginURL := opts.input.AutheliaURL()
	return em.DoneData(loginURL, map[string]string{"loginUrl": loginURL})
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// validateInstallDisk refuses anything that is not a plain device path. It
// cannot prove the device exists (the node is remote) or that it is not the
// boot disk; that is why the operator must also repeat it with --confirm-wipe.
func validateInstallDisk(disk string) error {
	if disk == "" {
		return fmt.Errorf("--install-disk is required (for example /dev/vda or /dev/nvme0n1)")
	}
	if !strings.HasPrefix(disk, "/dev/") || disk == "/dev/" {
		return fmt.Errorf("install disk %q must be an absolute path under /dev/", disk)
	}
	if disk != strings.TrimSpace(disk) || strings.ContainsAny(disk, " \t\r\n") {
		return fmt.Errorf("install disk %q must not contain whitespace", disk)
	}
	if strings.Contains(disk, "..") || strings.ContainsAny(disk, ";&|$`<>()*?[]{}\"'") {
		return fmt.Errorf("install disk %q contains an unsafe character", disk)
	}
	return nil
}

var preflightTimeout = 5 * time.Second

func packFS(dir string) (fs.FS, error) {
	if dir == "" {
		return embeddedpack.FS, nil
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	return os.DirFS(dir), nil
}

// resumeDecision validates the requested mode against the persisted state
// **and the node we actually found**. Returning an error means "do not touch
// the node".
//
// The node state matters: a saved state describing a completed install while
// the node is sitting in maintenance is a reinstall, not a resume, and must
// not dead-end the GUI.
func resumeDecision(resume bool, st *state.State, node preflight.NodeState) error {
	installedState := st != nil && st.StepDone("bootstrap")
	if resume {
		if st == nil {
			return errors.New("--resume needs a state file from the interrupted install")
		}
		if !st.StepDone("talos-config") {
			return errors.New("the state never finished the Talos config; this is a fresh install, not a resume")
		}
		if node == preflight.Maintenance {
			return errors.New(
				"the node is in maintenance but the saved state describes an installed node; " +
					"pass --reinstall to move the old state aside and install fresh")
		}
		return nil
	}
	if !installedState {
		return nil
	}
	switch node {
	case preflight.Installed:
		return errors.New("the node is already installed; pass --resume with the state file")
	case preflight.Maintenance:
		return errors.New(
			"the saved state describes an installed node but this node is in maintenance; " +
				"pass --reinstall to move the old state aside and re-key it")
	default:
		return nil
	}
}

func parse(args []string) (options, error) {
	var o options
	var addResolver, noJSON, adminStdin bool
	var deprecatedPassword, dnsCSV, ntpCSV string

	fs := flag.NewFlagSet("naslos-install", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.input.NodeIP, "node-ip", "", "IPv4 address of the Talos node (required)")
	fs.StringVar(&o.input.Domain, "domain", "", "local domain / appliance name (required)")
	fs.StringVar(&o.input.Name, "name", "", "advertised SMB/mDNS name (default: domain's first label)")
	fs.StringVar(&o.input.AdminUser, "admin-user", "", "first administrator username (required)")
	fs.BoolVar(&adminStdin, "admin-password-stdin", false, "read the administrator password from stdin (one line)")
	// Kept only so an older caller gets a clear error instead of "flag provided
	// but not defined"; it must never accept the value.
	fs.StringVar(&deprecatedPassword, "admin-password", "", "removed: the password is visible in the process list")
	fs.BoolVar(&addResolver, "add-resolver", false, "add the name to the local hosts file (best effort)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "validate inputs and the pack, then stop before touching the node")
	fs.BoolVar(&o.resume, "resume", false, "continue a previously interrupted install of an already-installed node")
	fs.BoolVar(&o.reinstall, "reinstall", false, "move the saved state aside and install fresh (required when the node is in maintenance but the state says installed)")
	fs.BoolVar(&o.listDisks, "list-disks", false, "list the node's whole disks and exit (choose one with --install-disk)")
	fs.BoolVar(&o.packInfo, "pack-info", false, "print the embedded install pack metadata (version, Talos version, ISO URL) as JSON and exit")
	fs.StringVar(&o.installDisk, "install-disk", "", "disk Talos installs to, e.g. /dev/vda (required; never inferred)")
	fs.StringVar(&o.confirmWipe, "confirm-wipe", "", "repeat --install-disk to confirm erasing it (required unless --dry-run)")
	fs.BoolVar(&noJSON, "no-json-progress", false, "write human-readable progress instead of NDJSON")
	fs.StringVar(&o.packDir, "pack-dir", "", "use a pack directory instead of the embedded pack")
	fs.StringVar(&o.stateDir, "state-dir", "", "state directory (default: user config dir)")
	fs.StringVar(&o.outputDir, "output-dir", "", "directory where the recovery archive is written (default: ~/Downloads)")
	fs.StringVar(&o.nodeFingerprint, "node-fingerprint", "", "expected SHA-256 fingerprint of the node's :50000 maintenance TLS certificate")
	fs.StringVar(&o.decryptRecovery, "decrypt-recovery", "", "decrypt a .zip.enc recovery archive using NASLOS_RECOVERY_PASSPHRASE and exit")
	fs.StringVar(&o.input.StaticCIDR, "static-cidr", "", "optional static IPv4 CIDR for the node (e.g. 192.0.2.10/24; disables DHCP)")
	fs.StringVar(&o.input.Gateway, "gateway", "", "IPv4 default gateway (required with --static-cidr)")
	fs.StringVar(&dnsCSV, "dns", "", "comma-separated DNS server IP addresses")
	fs.StringVar(&ntpCSV, "ntp", "", "comma-separated NTP server hostnames/IPs")
	fs.StringVar(&o.configFile, "config", "", "load non-secret install inputs from a JSON file (flags override file values)")
	fs.StringVar(&o.writeConfig, "write-config", "", "write validated non-secret install inputs to a JSON file and exit")
	fs.BoolVar(&o.discover, "discover", false, "scan local /24 subnets for Talos maintenance-mode (:50000) nodes and print JSON")
	fs.StringVar(&o.doctorPath, "doctor", "", "inspect a recovery archive (.zip or .zip.enc) and print JSON diagnostics")
	fs.BoolVar(&o.jsonProgress, "json-progress", true, "stream newline-delimited JSON progress on stdout")

	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	setFlags := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
	if o.configFile != "" {
		rawCfg, err := os.ReadFile(o.configFile)
		if err != nil {
			return o, fmt.Errorf("reading --config %s: %w", o.configFile, err)
		}
		var fileIn config.Input
		dec := json.NewDecoder(bytes.NewReader(rawCfg))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&fileIn); err != nil {
			return o, fmt.Errorf("parsing --config %s: %w", o.configFile, err)
		}
		if err := dec.Decode(&struct{}{}); err != io.EOF {
			return o, fmt.Errorf("parsing --config %s: unexpected trailing content", o.configFile)
		}
		if !setFlags["node-ip"] && o.input.NodeIP == "" {
			o.input.NodeIP = fileIn.NodeIP
		}
		if !setFlags["domain"] && o.input.Domain == "" {
			o.input.Domain = fileIn.Domain
		}
		if !setFlags["name"] && o.input.Name == "" {
			o.input.Name = fileIn.Name
		}
		if !setFlags["admin-user"] && o.input.AdminUser == "" {
			o.input.AdminUser = fileIn.AdminUser
		}
		if !setFlags["add-resolver"] {
			addResolver = fileIn.AddResolver
		}
		if !setFlags["static-cidr"] && o.input.StaticCIDR == "" {
			o.input.StaticCIDR = fileIn.StaticCIDR
		}
		if !setFlags["gateway"] && o.input.Gateway == "" {
			o.input.Gateway = fileIn.Gateway
		}
		if !setFlags["dns"] && len(fileIn.DNSServers) > 0 {
			o.input.DNSServers = fileIn.DNSServers
		}
		if !setFlags["ntp"] && len(fileIn.NTPServers) > 0 {
			o.input.NTPServers = fileIn.NTPServers
		}
	}
	if dnsCSV != "" {
		for _, item := range strings.Split(dnsCSV, ",") {
			if t := strings.TrimSpace(item); t != "" {
				o.input.DNSServers = append(o.input.DNSServers, t)
			}
		}
	}
	if ntpCSV != "" {
		for _, item := range strings.Split(ntpCSV, ",") {
			if t := strings.TrimSpace(item); t != "" {
				o.input.NTPServers = append(o.input.NTPServers, t)
			}
		}
	}
	if deprecatedPassword != "" {
		return o, fmt.Errorf("--admin-password was removed because it is visible in the process list; use --admin-password-stdin or NASLOS_ADMIN_PASSWORD")
	}
	if o.input.AdminPassword == "" {
		if v, ok := os.LookupEnv("NASLOS_ADMIN_PASSWORD"); ok && v != "" {
			o.input.AdminPassword = v
			_ = os.Unsetenv("NASLOS_ADMIN_PASSWORD")
		} else if adminStdin {
			line, readErr := bufio.NewReader(os.Stdin).ReadString('\n')
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return o, fmt.Errorf("reading the administrator password from stdin: %w", readErr)
			}
			o.input.AdminPassword = strings.TrimRight(line, "\r\n")
		}
	}
	if v, ok := os.LookupEnv("NASLOS_RECOVERY_PASSPHRASE"); ok && v != "" {
		o.recoveryPassphrase = v
		_ = os.Unsetenv("NASLOS_RECOVERY_PASSPHRASE")
	}
	// --json-progress is on by default; keep the flag explicit for the contract,
	// while `--no-json-progress` is the human-readable escape hatch.
	o.jsonProgress = o.jsonProgress && !noJSON
	o.input.AddResolver = addResolver
	if o.stateDir == "" {
		p, err := state.DefaultPath()
		if err != nil {
			return o, err
		}
		o.stateDir = filepath.Dir(p)
	}
	return o, nil
}
