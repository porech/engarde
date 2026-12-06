package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
	"golang.zx2c4.com/wireguard/ipc/namedpipe"
	"golang.zx2c4.com/wireguard/windows/conf"
)

const pipePrefix = `\\.\pipe\ProtectedPrefix\Administrators\Engarde\startup-`
const startupTimeout = 60 * time.Second

type windowsProfile struct {
	Settings settings
	Profile  string
	Extra    []string
}

func serviceName(name string) string { return "Engarde$" + name }

func internalCommand(args []string) (bool, error) {
	if args[0] != "_service" {
		return false, nil
	}
	if len(args) != 2 || !validName(args[1]) {
		return true, errors.New("invalid tunnel service name")
	}
	return true, svc.Run(serviceName(args[1]), tunnelService(args[1]))
}

func managePlatform(action, path, name string, extra extraPaths, config string) error {
	manager, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("open Service Control Manager as administrator: %w", err)
	}
	defer manager.Disconnect()
	if action == "status" {
		s, err := manager.OpenService(serviceName(name))
		if err != nil {
			return err
		}
		defer s.Close()
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State != svc.Running {
			return fmt.Errorf("%s is not running (service state %d)", name, st.State)
		}
		c, err := namedpipe.DialTimeout(`\\.\pipe\ProtectedPrefix\Administrators\WireGuard\`+name, 5*time.Second)
		if err != nil {
			return err
		}
		return showStatus(c, name, os.Stdout)
	}
	if action == "down" {
		s, err := manager.OpenService(serviceName(name))
		if err != nil {
			return err
		}
		defer s.Close()
		return removeService(s)
	}
	opts, err := readSettings(config)
	if err != nil {
		return err
	}
	cfg, err := conf.LoadFromPath(path)
	if err != nil {
		return errors.New("invalid or unreadable WireGuard for Windows profile")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return err
	}
	// A LocalSystem service must load its binary and wintun.dll from the
	// administrator-installed application directory.
	installed := filepath.Join(programFiles, "Engarde")
	real, err := filepath.EvalSymlinks(filepath.Dir(exe))
	if err != nil {
		return err
	}
	if !strings.EqualFold(real, installed) {
		return fmt.Errorf("install wg-engarde.exe and wintun.dll in %s before starting a tunnel service", installed)
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(nonce[:])
	sd, err := windows.SecurityDescriptorFromString("O:BAG:BAD:P(A;;GA;;;SY)(A;;GA;;;BA)")
	if err != nil {
		return err
	}
	pipe, err := (&namedpipe.ListenConfig{SecurityDescriptor: sd}).Listen(pipePrefix + token)
	if err != nil {
		return err
	}
	defer pipe.Close()
	s, err := manager.CreateService(serviceName(name), exe, mgr.Config{DisplayName: "Engarde " + name, StartType: mgr.StartManual, SidType: windows.SERVICE_SID_TYPE_UNRESTRICTED}, "_service", name)
	if err != nil {
		return err
	}
	defer s.Close()
	if err = s.Start(token); err != nil {
		s.Delete()
		return err
	}
	done := make(chan error, 1)
	go func() {
		c, err := pipe.Accept()
		if err == nil {
			defer c.Close()
			c.SetDeadline(time.Now().Add(startupTimeout))
			err = json.NewEncoder(c).Encode(windowsProfile{opts, cfg.ToWgQuick(), extra})
			if err == nil {
				var status string
				err = json.NewDecoder(c).Decode(&status)
				if err == nil && status != "OK" {
					err = errors.New(status)
				}
			}
		}
		done <- err
	}()
	select {
	case err = <-done:
	case <-time.After(startupTimeout):
		err = errors.New("timeout starting tunnel service")
	}
	if err != nil {
		pipe.Close()
		return errors.Join(err, removeService(s))
	}
	desc := opts.Server.Description
	for _, p := range cfg.Peers {
		if !p.Endpoint.IsEmpty() {
			desc = opts.Client.Description
			break
		}
	}
	if desc != "" {
		fmt.Fprintln(os.Stderr, desc)
	}
	return nil
}

func removeService(s *mgr.Service) error {
	deadline := time.Now().Add(startupTimeout)
	for {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == svc.Stopped {
			break
		}
		if st.State == svc.Running {
			_, err = s.Control(svc.Stop)
			if err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) && !errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) {
				return err
			}
		}
		if time.Now().After(deadline) {
			return errors.New("timeout stopping tunnel service")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return s.Delete()
}

type tunnelService string

func (h tunnelService) Execute(args []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending, WaitHint: 60000}
	if len(args) != 2 || len(args[1]) != 32 {
		return false, uint32(windows.ERROR_INVALID_PARAMETER)
	}
	if _, err := hex.DecodeString(args[1]); err != nil {
		return false, uint32(windows.ERROR_INVALID_PARAMETER)
	}
	admin, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return false, 1
	}
	c, err := (&namedpipe.DialConfig{ExpectedOwner: admin}).DialTimeout(pipePrefix+args[1], startupTimeout)
	if err != nil {
		return false, 1
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(startupTimeout))
	var input windowsProfile
	if err = json.NewDecoder(io.LimitReader(c, 8<<20)).Decode(&input); err != nil {
		return false, 1
	}
	ready := func() error {
		status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
		if err := json.NewEncoder(c).Encode("OK"); err != nil {
			return err
		}
		return c.Close()
	}
	if err = runWindowsProfile(string(h), input, ready, requests, status); err != nil {
		json.NewEncoder(c).Encode(err.Error())
		return false, 1
	}
	return false, 0
}

func acceptUAPI(u net.Listener, handle func(net.Conn), done chan<- error) {
	for {
		c, err := u.Accept()
		if err != nil {
			done <- err
			return
		}
		go handle(c)
	}
}

func runRelay(program string, args []string) error {
	cmd := exec.Command(program, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
