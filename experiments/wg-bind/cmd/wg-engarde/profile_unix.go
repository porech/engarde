//go:build linux || darwin

package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	wgbind "github.com/porech/engarde/v2/experiments/wg-bind"
	"golang.org/x/sys/unix"
)

const runDir = "/var/run/wireguard"
const ownerDir = runDir + "/engarde"

//go:embed quick/linux.bash
var linuxQuick string

//go:embed quick/darwin.bash
var darwinQuick string

type owner struct {
	Name   string
	Device uint64
	Inode  uint64
}

func socketOwner(name string) (owner, error) {
	if !validName(name) {
		return owner{}, errors.New("invalid interface name")
	}
	st, err := os.Lstat(filepath.Join(runDir, name+".sock"))
	if err != nil {
		return owner{}, err
	}
	if st.Mode()&os.ModeSocket == 0 {
		return owner{}, errors.New("not a WireGuard control socket")
	}
	sys := st.Sys().(*syscall.Stat_t)
	return owner{name, uint64(sys.Dev), uint64(sys.Ino)}, nil
}

func owned(logical string) (owner, error) {
	var expected owner
	data, err := os.ReadFile(filepath.Join(ownerDir, logical+".owner"))
	if err != nil {
		return owner{}, err
	}
	if err = json.Unmarshal(data, &expected); err != nil {
		return owner{}, err
	}
	actual, err := socketOwner(expected.Name)
	if err != nil {
		return owner{}, err
	}
	if actual != expected {
		return owner{}, errors.New("control socket was replaced")
	}
	return actual, nil
}

func recordOwner(logical, name string) error {
	id, err := socketOwner(name)
	if err != nil {
		return err
	}
	data, err := json.Marshal(id)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(ownerDir, "owner-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	err = errors.Join(err, tmp.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(ownerDir, logical+".owner"))
}

func managePlatform(action, path, name string, extra extraPaths, config string) error {
	if os.Geteuid() != 0 {
		return errors.New("run profile commands with administrator privileges (sudo wg-engarde ...)")
	}
	if err := os.MkdirAll(ownerDir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(ownerDir, name+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	if action == "status" || action == "down" {
		actual, err := owned(name)
		if err != nil {
			return fmt.Errorf("%s is not an active managed Engarde interface: %w", name, err)
		}
		if action == "status" {
			c, err := net.Dial("unix", filepath.Join(runDir, actual.Name+".sock"))
			if err != nil {
				return err
			}
			return showStatus(c, actual.Name, os.Stdout)
		}
	}
	if action == "up" {
		if _, err = owned(name); err == nil {
			return fmt.Errorf("%s already active", name)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	script := linuxQuick
	if runtime.GOOS == "darwin" {
		script = darwinQuick
	}
	dir, err := os.MkdirTemp(ownerDir, "quick-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "wg-engarde")
	if err = os.WriteFile(file, []byte(script), 0600); err != nil {
		return err
	}
	if strings.ContainsRune(path, os.PathSeparator) || strings.HasSuffix(path, ".conf") {
		path, err = filepath.Abs(path)
		if err != nil {
			return err
		}
	}
	cmd := exec.Command("bash", file, action, path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	opts, err := json.Marshal(extra)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(name))
	cmd.Env = append(os.Environ(), fmt.Sprintf("ENGARDE_DNS_NAME=eg%x", digest[:6]), "ENGARDE_SETTINGS="+config, "ENGARDE_EXE="+exe, "ENGARDE_EXTRA_PATHS="+string(opts))
	runErr := cmd.Run()
	// A failing PreDown or SaveConfig leaves the device running for retry.
	// A failing PostUp or PostDown may already have torn it down.
	if runErr != nil {
		if _, activeErr := owned(name); activeErr == nil {
			return runErr
		}
	}
	if action == "down" || runErr != nil {
		// A subsequent up can reuse the same interface name immediately.
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := net.InterfaceByName(managedDeviceName(name)); err != nil {
				break
			}
			if time.Now().After(deadline) {
				return errors.Join(runErr, fmt.Errorf("timed out closing %s", name))
			}
			time.Sleep(20 * time.Millisecond)
		}
		// The TUN can disappear just before the daemon releases its web listener.
		// Wait for all daemon defers before allowing an immediate next up.
		life, err := daemonLock(name)
		if err != nil {
			return errors.Join(runErr, err)
		}
		defer life.Close()
		for {
			err = unix.Flock(int(life.Fd()), unix.LOCK_EX|unix.LOCK_NB)
			if err == nil {
				break
			}
			if !errors.Is(err, unix.EWOULDBLOCK) || time.Now().After(deadline) {
				return errors.Join(runErr, fmt.Errorf("waiting for %s daemon: %w", name, err))
			}
			time.Sleep(20 * time.Millisecond)
		}
		os.Remove(filepath.Join(ownerDir, name+".owner"))
		os.Remove(filepath.Join(ownerDir, name+".paths"))
	}
	return runErr
}

func daemonLock(name string) (*os.File, error) {
	return os.OpenFile(filepath.Join(ownerDir, name+".daemon"), os.O_CREATE|os.O_RDWR, 0600)
}
func managedDeviceName(name string) string {
	data, err := os.ReadFile(filepath.Join(ownerDir, name+".owner"))
	var info owner
	if err == nil && json.Unmarshal(data, &info) == nil {
		return info.Name
	}
	return name
}

// The daemon inherits only its numeric transport addresses, never the profile
// or its keys in argv. fd 3 synchronizes the UAPI listener with wg-quick.
func internalCommand(args []string) (bool, error) {
	switch args[0] {
	case "_save-endpoints":
		if len(args) != 2 {
			return true, errors.New("missing profile")
		}
		return true, saveEndpoints(args[1], os.Stdin, os.Stdout)
	case "_resolve":
		_, err := normalize(os.Stdin, os.Stdout)
		return true, err
	case "_start":
		if len(args) != 3 || !validName(args[1]) || !validName(args[2]) {
			return true, errors.New("invalid managed interface")
		}
		eps, err := normalize(os.Stdin, io.Discard)
		if err != nil {
			return true, err
		}
		var extra extraPaths
		if err = json.Unmarshal([]byte(os.Getenv("ENGARDE_EXTRA_PATHS")), &extra); err != nil {
			return true, err
		}
		groups, err := pathGroups(eps, extra)
		if err != nil {
			return true, err
		}
		cfg, err := readSettings(os.Getenv("ENGARDE_SETTINGS"))
		if err != nil {
			return true, err
		}
		if desc := cfg.role(groups).Description; desc != "" {
			fmt.Fprintln(os.Stderr, desc)
		}
		return true, launch(args[1], args[2], groups)
	case "_serve":
		if len(args) != 4 || !validName(args[1]) || !validName(args[2]) {
			return true, errors.New("invalid daemon arguments")
		}
		ready := os.NewFile(3, "up")
		if ready == nil {
			return true, errors.New("missing startup pipe")
		}
		defer ready.Close()
		life, err := daemonLock(args[1])
		if err != nil {
			fmt.Fprintln(ready, err)
			return true, err
		}
		defer life.Close()
		if err = unix.Flock(int(life.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			fmt.Fprintln(ready, err)
			return true, err
		}
		var groups [][]string
		err = json.Unmarshal([]byte(args[3]), &groups)
		if err == nil {
			var b *wgbind.ProfileBind
			var cfg settings
			cfg, err = readSettings(os.Getenv("ENGARDE_SETTINGS"))
			if err != nil {
				fmt.Fprintln(ready, err)
				return true, err
			}
			opts := cfg.role(groups)
			b, err = wgbind.NewManaged(groups, opts)
			if err == nil {
				stop, startErr := startManager(b, opts.WebManager)
				if startErr != nil {
					fmt.Fprintln(ready, startErr)
					return true, startErr
				}
				defer stop()
				err = serve(args[2], b, func(actual string) error {
					var paths strings.Builder
					for _, addr := range b.OuterAddresses() {
						fmt.Fprintln(&paths, "path", addr)
					}
					if err := os.WriteFile(filepath.Join(ownerDir, args[1]+".paths"), []byte(paths.String()), 0600); err != nil {
						return err
					}
					if err := recordOwner(args[1], actual); err != nil {
						return err
					}
					_, err := io.WriteString(ready, "OK\n")
					ready.Close()
					return err
				})
			}
		}
		if err != nil {
			fmt.Fprintln(ready, err)
		}
		return true, err
	default:
		return false, nil
	}
}

func launch(logical, device string, groups [][]string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	data, err := json.Marshal(groups)
	if err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd := exec.Command(exe, "_serve", logical, device, string(data))
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return err
	}
	r.SetReadDeadline(time.Now().Add(60 * time.Second))
	result, err := io.ReadAll(io.LimitReader(r, 8192))
	if err != nil || string(result) != "OK\n" {
		cmd.Process.Kill()
		cmd.Wait()
		if err != nil {
			return fmt.Errorf("start %s: %w", logical, err)
		}
		message := strings.TrimSpace(string(result))
		if message == "" {
			message = "daemon exited before reporting ready"
		}
		return fmt.Errorf("start %s: %s", logical, message)
	}
	return cmd.Process.Release()
}

func runRelay(program string, args []string) error {
	return syscall.Exec(program, append([]string{program}, args...), os.Environ())
}
