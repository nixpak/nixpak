package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

// From security-context-v1.xml: https://gitlab.freedesktop.org/wayland/wayland-protocols/-/blob/18c75ca1ac8eb1aaa5f9ef0bb0ceaf01bf4fec95/staging/security-context/security-context-v1.xml
const (
	WpSecurityContextManagerV1ReqDestroy        = iota // ()
	WpSecurityContextManagerV1ReqCreateListener        // (id new_id<wp_security_context_v1>, listen_fd fd, close_fd fd)
)

const (
	WpSecurityContextManagerV1ErrInvalidListenFd = 1
	WpSecurityContextManagerV1ErrNested          = 2
)

const (
	WpSecurityContextV1ReqDestroy          = iota // ()
	WpSecurityContextV1ReqSetSandboxEngine        // (name string)
	WpSecurityContextV1ReqSetApplicationId        // (app_id string)
	WpSecurityContextV1ReqSetInstanceId           // (instance_id string)
	WpSecurityContextV1ReqCommit                  // ()
)

const (
	WpSecurityContextV1ErrAlreadyUsed     = 1
	WpSecurityContextV1ErrAlreadySet      = 2
	WpSecurityContextV1ErrInvalidMetadata = 3
)

const (
	wpScmInterface = "wp_security_context_manager_v1"
)

var ErrWpScmNotSupported = errors.New("wayland security context manager not found")

// Client-created object ids. Must appear in the order of first use.
const (
	WlRegistryId = 2 + iota
	SyncId
	WpScmId
	WpScId
	Sync2Id
)

func getWpScmName(wconn io.Writer, rconn io.Reader) (uint32, error) {
	rec := WlMessageRecorder{}

	// Send wl_display.get_registry
	rec.Header(WlDisplayId, WlDisplayReqGetRegistry)
	rec.Uint32(WlRegistryId)
	rec.Header(WlDisplayId, WlDisplayReqSync)
	rec.Uint32(SyncId)
	_, err := wconn.Write(rec.Finish())
	if err != nil {
		return 0, fmt.Errorf("sending request: %w", err)
	}

	// Process wl_registry.global events to get security context manager name
	var wpScmName uint32 = 0
loop:
	for {
		msg, object, opcode, err := WlReadMessage(rconn)
		if err != nil {
			return 0, fmt.Errorf("reading message: %w", err)
		}

		switch {
		case object == WlDisplayId && opcode == WlDisplayEvError:
			return 0, WlWrapError(msg)
		case object == SyncId && opcode == WlCallbackEvDone:
			break loop
		case object == WlRegistryId && opcode == WlRegistryEvGlobal:
			msg, name, err := WlReadUint32(msg)
			if err != nil {
				return 0, fmt.Errorf("reading wl_registry.global name field: %w", err)
			}
			msg, wlInterface, err := WlReadString(msg)
			if err != nil {
				return 0, fmt.Errorf("reading wl_registry.global interface field: %w", err)
			}
			msg, version, err := WlReadUint32(msg)
			if err != nil {
				return 0, fmt.Errorf("reading wl_registry.global.version field: %w", err)
			}
			if wlInterface == wpScmInterface && version >= 1 {
				wpScmName = name
			}
		}
	}
	if wpScmName == 0 {
		return 0, ErrWpScmNotSupported
	}
	return wpScmName, nil
}

func GetFilteredWaylandSocket(sandboxEngine string, appId string) (string, *os.File, error) {
	xdgRuntimeDir := requiredEnv("XDG_RUNTIME_DIR")
	waylandDisplay := os.Getenv("WAYLAND_DISPLAY")
	if waylandDisplay == "" {
		waylandDisplay = "wayland-0"
	}
	var waylandSocketPath string
	if waylandDisplay[0] == '/' {
		waylandSocketPath = waylandDisplay
	} else {
		waylandSocketPath = filepath.Join(xdgRuntimeDir, waylandDisplay)
	}
	addr, _ := net.ResolveUnixAddr("unix", waylandSocketPath)
	wconn, err := net.DialUnix("unix", nil, addr)
	if err != nil {
		return "", nil, fmt.Errorf("error dialing wayland socket: %w", err)
	}
	defer wconn.Close()
	rconn := bufio.NewReader(wconn)

	wpScmName, err := getWpScmName(wconn, rconn)
	if err != nil {
		return "", nil, fmt.Errorf("getting security context manager name: %w", err)
	}

	rec := WlMessageRecorder{}
	// Record requests for creating a filtered wayland socket.
	rec.Header(WlRegistryId, WlRegistryReqBind)
	rec.Uint32(wpScmName)
	rec.String(wpScmInterface)
	rec.Uint32(1) // version
	rec.Uint32(WpScmId)

	rec.Header(WpScmId, WpSecurityContextManagerV1ReqCreateListener)
	rec.Uint32(WpScId)
	// We pass listenFd and closeFd in WriteMsgUnix.

	rec.Header(WpScId, WpSecurityContextV1ReqSetSandboxEngine)
	rec.String(sandboxEngine)

	rec.Header(WpScId, WpSecurityContextV1ReqSetApplicationId)
	rec.String(appId)

	rec.Header(WpScId, WpSecurityContextV1ReqSetInstanceId)
	rec.String(instanceId())

	rec.Header(WpScId, WpSecurityContextV1ReqCommit)
	rec.Header(WpScId, WpSecurityContextV1ReqDestroy)
	rec.Header(WpScmId, WpSecurityContextManagerV1ReqDestroy)

	rec.Header(WlDisplayId, WlDisplayReqSync)
	rec.Uint32(Sync2Id)

	// Create listen_fd(filteredWaylandSock) and close_fd(closeFile)
	socketPath := filepath.Join(xdgRuntimeDir, "nixpak-wayland-securecontext-"+instanceId())
	newAddr, _ := net.ResolveUnixAddr("unix", socketPath)
	filteredWaylandSock, err := net.ListenUnix("unix", newAddr)
	if err != nil {
		return "", nil, fmt.Errorf("listening to filtered wayland socket: %w", err)
	}
	defer filteredWaylandSock.Close() // we send a copy to compositor, after that we should close our socket
	listenConn, _ := filteredWaylandSock.SyscallConn()

	failed := true
	closeFile, syncFile, err := os.Pipe()
	if err != nil {
		return "", nil, fmt.Errorf("creating pipe: %w", err)
	}
	defer closeFile.Close()
	defer func() {
		if failed {
			syncFile.Close()
		}
	}()

	// Send batch with listen_fd and close_fd attached
	err2 := listenConn.Control(func(listenFd uintptr) {
		_, _, err = wconn.WriteMsgUnix(rec.Finish(), syscall.UnixRights(int(listenFd), int(closeFile.Fd())), nil)
	})
	if err != nil {
		return "", nil, fmt.Errorf("sending request batch: %w", err)
	}
	if err2 != nil {
		return "", nil, fmt.Errorf("controlling socket: %w", err2) // should never happen, but I'm not 100% sure
	}

	// Wait for sync
loop:
	for {
		msg, object, opcode, err := WlReadMessage(rconn)
		if err != nil {
			return "", nil, fmt.Errorf("reading message: %w", err)
		}

		switch {
		case object == WlDisplayId && opcode == WlDisplayEvError:
			return "", nil, WlWrapError(msg)
		case object == Sync2Id && opcode == WlCallbackEvDone:
			break loop
		}
	}
	failed = false
	filteredWaylandSock.SetUnlinkOnClose(false)
	return socketPath, syncFile, nil
}
