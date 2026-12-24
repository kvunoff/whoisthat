package TCPServer

import (
	"whoisthat-core/lib"
	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/xraymgr"
	"whoisthat-core/structs"
)

func (s *Server) handleStatusChange() {
	for status := range s.proxy_manager.StatusChanged {
		logger.Debug("Connection status:", status.Connection)
		s.Broadcast(lib.CreateJsonNotification("status-changed", status))
	}
}

func (s *Server) handleTunModeStatusChange() {
	for status := range s.tun_manager.StatusChanged {
		logger.Debug("TUN mode:", status)
		s.Broadcast(lib.CreateJsonNotification("tun-status-changed", structs.TunStatus{IsEnabled: status}))
	}
}

func (s *Server) handleTrafficSamples() {
	for sample := range s.proxy_manager.StatsChanged {
		s.Broadcast(lib.CreateJsonNotification("traffic-sample", sample))
	}
}

func (s *Server) handleXrayStatus() {
	xraymgr.GetManager().SetProgressCallback(func(st structs.XrayStatusInfo) {
		s.Broadcast(lib.CreateJsonNotification("xray-progress", structs.XrayProgressNotification{
			Status:          st.Status,
			Version:         st.Version,
			Progress:        st.Progress,
			BytesDownloaded: st.BytesDownloaded,
			TotalBytes:      st.TotalBytes,
			Error:           st.Error,
		}))
	})
}
