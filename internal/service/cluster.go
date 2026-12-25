package service

import (
	"errors"

	"github.com/bealerted/bealerted/internal/cluster"
)

// joinCluster shares the silences and the notifications with the other instances.
func (s *Service) joinCluster() error {
	switch {
	case s.dispatcher == nil:
		return errors.New("a cluster requires route and receivers in the configuration")
	case s.options.LogNotifications:
		return errors.New("an instance that only logs its notifications cannot be in a cluster: the others would believe that they are sent")
	}
	if s.options.Web.Users() > 0 && s.options.PeerToken == "" {
		return errors.New("a cluster with passwords needs a token, which the instances use instead of a password")
	}
	timeout := s.options.PeerTimeout
	if timeout == 0 {
		timeout = cluster.DefaultPeerTimeout
	}
	c, err := cluster.New(cluster.Options{Peers: s.options.Peers, Token: s.options.PeerToken, TLS: s.options.PeerTLS, PeerTimeout: timeout, Log: s.log}, sharedState{s})
	if err != nil {
		return err
	}
	s.cluster = c
	s.dispatcher.Join(c)
	return nil
}

// sharedState is what the instances of a cluster share.
type sharedState struct{ service *Service }

// Since implements cluster.State.
func (s sharedState) Since(p cluster.Position) (changes cluster.Changes, now cluster.Position) {
	changes.Silences, now.Silences = s.service.silences.Since(p.Silences)
	changes.Notifications, now.Notifications = s.service.dispatcher.Since(p.Notifications)
	if s.service.digests != nil {
		changes.Digests, now.Digests = s.service.digests.Since(p.Digests)
	}
	return changes, now
}

// Merge implements cluster.State.
func (s sharedState) Merge(c cluster.Changes) {
	if merged := s.service.silences.Merge(c.Silences); len(merged) > 0 {
		for _, one := range merged {
			s.service.log.Info("silence received from the cluster", "id", logText(one.ID), "matchers", logText(one.Matchers.String()),
				"from", one.StartsAt, "to", one.EndsAt, "by", logText(one.CreatedBy), "comment", logText(one.Comment))
		}
		s.service.silencesChanged()
	}
	if s.service.dispatcher.Merge(c.Notifications) {
		s.service.recordSent(c.Notifications)
		s.service.cluster.Changed()
	}
	if s.service.digests != nil && s.service.digests.Merge(c.Digests) {
		s.service.persistence.saveDigests()
		s.service.cluster.Changed()
	}
}

// silencesChanged stores the silences and gives them to the other instances.
func (s *Service) silencesChanged() {
	s.persistence.saveSilences()
	s.cluster.Changed()
}

// clusterStatus has the format of Alertmanager.
func (s *Service) clusterStatus() map[string]any {
	peers := []map[string]string{}
	if s.cluster == nil {
		return map[string]any{"status": "disabled", "peers": peers}
	}
	status := s.cluster.Status()
	for _, m := range status.Members {
		peers = append(peers, map[string]string{"name": m.ID, "address": m.Address})
	}
	state := "settling"
	if status.Ready {
		state = "ready"
	}
	return map[string]any{"name": status.ID, "status": state, "peers": peers}
}
