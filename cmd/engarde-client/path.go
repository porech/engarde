package main

import (
	"net"
	"time"

	"github.com/porech/engarde/v2/internal/protocol"
	log "github.com/sirupsen/logrus"
)

type validation struct {
	until, renew, nextSend, nextHint time.Time
	hello, proof                     []byte
	proofTime                        time.Time
	lease                            time.Duration
	pendingFeatures, activeFeatures  protocol.Capabilities
}

func (r *sendingRoutine) send(p []byte) error {
	if clConfig.WriteTimeout > 0 {
		r.SrcSock.SetWriteDeadline(time.Now().Add(clConfig.WriteTimeout * time.Millisecond))
	}
	_, err := r.SrcSock.WriteToUDP(p, r.DstAddr)
	return err
}

// Called with the fan-out buffer exclusively owned until the UDP write returns.
func (r *sendingRoutine) sendData(p []byte) error {
	if r.validation.activeFeatures&protocol.MarkedUplinks != 0 {
		p[3] = protocol.UplinkMarker
		defer func() { p[3] = 0 }()
	}
	err := r.send(p)
	if err == nil && clConfig.WebManager.ListenAddr != "" {
		r.tx++
	}
	return err
}

// Called under sendingChannelsMutex. A renewal leaves the existing lease
// usable while its replacement is in flight.
func (r *sendingRoutine) tick(now time.Time) error {
	v := &r.validation
	if now.Before(v.renew) || now.Before(v.nextSend) {
		return nil
	}
	if v.hello == nil {
		var err error
		v.hello, err = protocol.NewMixedHello(publicID)
		if err != nil {
			return err
		}
	}
	retry := time.Second
	if v.lease > 0 && v.lease/4 < retry {
		retry = v.lease / 4
	}
	v.nextSend = now.Add(retry)
	if v.proof != nil && now.Sub(v.proofTime) < protocol.CookieLifetime && now.Sub(v.proofTime) < v.lease/2 {
		return r.send(v.proof)
	}
	v.proof = nil
	return r.send(v.hello)
}

func (r *sendingRoutine) control(p []byte, now time.Time) error {
	v := &r.validation
	switch protocol.Kind(p) {
	case protocol.Challenge:
		if v.proof != nil {
			return nil
		}
		proof, lease, selected := protocol.NewProof(identity, v.hello, p)
		if proof == nil {
			return nil
		}
		v.proof = proof
		v.lease = lease
		v.pendingFeatures = selected
		v.proofTime = now
		return r.send(proof)
	case protocol.Ready:
		if !protocol.AcceptReady(p, v.proof) {
			return nil
		}
		v.activeFeatures = v.pendingFeatures
		v.until = v.proofTime.Add(v.lease)
		v.renew = v.proofTime.Add(v.lease / 2)
		v.hello = nil
		v.proof = nil
		v.nextSend = time.Time{}
		if pending != nil && now.Before(v.until) {
			if err := r.sendData(pending); err != nil {
				return err
			}
			if clConfig.WebManager.ListenAddr != "" {
				packetsSent++
			}
			pending = nil
		}
	case protocol.Revalidate:
		if v.activeFeatures&protocol.FastRevalidation == 0 || !protocol.IsRevalidate(p) || v.hello != nil || now.Before(v.nextHint) {
			return nil
		}
		// This unauthenticated hint can expedite renewal, never revoke a lease.
		v.nextHint = now.Add(time.Second)
		v.renew = time.Time{}
		return r.tick(now)
	}
	return nil
}

func runPath(name string, r *sendingRoutine, wg *net.UDPConn) {
	defer func() {
		sendingChannelsMutex.Lock()
		defer sendingChannelsMutex.Unlock()
		if sendingChannels[name] == r {
			removeRoutine(name)
		}
	}()
	buf := make([]byte, 65535)
	// Periodic read deadlines drive retries even on an otherwise idle interface.
	var nextTick time.Time
	for {
		now := time.Now()
		if !now.Before(nextTick) {
			sendingChannelsMutex.Lock()
			err := r.tick(now)
			nextTick = r.validation.nextSend
			if r.validation.renew.After(nextTick) {
				nextTick = r.validation.renew
			}
			sendingChannelsMutex.Unlock()
			if err != nil {
				return
			}

			if r.SrcSock.SetReadDeadline(nextTick) != nil {
				return
			}
		}
		n, addr, err := r.SrcSock.ReadFromUDP(buf)
		if err != nil {
			if e, ok := err.(net.Error); ok && e.Timeout() {
				continue
			}
			return
		}
		if addr.Port != r.DstAddr.Port || !addr.IP.Equal(r.DstAddr.IP) {
			continue
		}
		p := buf[:n]
		now = time.Now()
		sendingChannelsMutex.Lock()
		if protocol.Data(p) {
			if now.Before(r.validation.until) && clConfig.WebManager.ListenAddr != "" {
				r.rx++
			}
			if localPeer != nil && now.Before(r.validation.until) {
				r.LastRec = now.Unix()
				_, err = wg.WriteToUDP(p, localPeer)
			}
		} else {
			err = r.control(p, now)
			nextTick = time.Time{}
		}
		sendingChannelsMutex.Unlock()
		if err != nil {
			log.WithError(err).Debug("Path write failed")
			return
		}
	}
}

func receiveFromWireguard(sock *net.UDPConn) {
	buf := make([]byte, 65535)
	for {
		n, src, err := sock.ReadFromUDP(buf)
		if err != nil {
			return
		}
		p := buf[:n]
		if !protocol.Data(p) {
			continue
		}
		now := time.Now()
		sendingChannelsMutex.Lock()
		localPeer = src
		sent := false
		for name, r := range sendingChannels {
			if !now.Before(r.validation.until) {
				continue
			}
			if err := r.sendData(p); err != nil {
				removeRoutine(name)
				continue
			}
			if clConfig.WebManager.ListenAddr != "" {
				if sent {
					extraCopies++
				} else {
					packetsSent++
				}
			}
			sent = true
		}
		if !sent && (pending == nil || p[0] == 1) {
			pending = append(pending[:0], p...)
		}
		sendingChannelsMutex.Unlock()
	}
}
