package sagent

import (
	"log"
	"time"
	"webscreen/sdriver"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

func (sa *Agent) ServeVideoStream() {
	if sa.videoCh == nil {
		log.Println("[Agent] Video channel is nil, skipping video streaming")
		sa.RecordError("video channel is nil")
		sa.Notify("Video channel is nil, cannot stream video.")
		return
	}

	// 如果没有 WebRTC 轨道，但有 WebSocket 回调，则走纯 WS 线路
	if sa.videoTrack == nil {
		if sa.OnVideoFrame != nil {
			for {
				select {
				case <-sa.done:
					return
				case vBox := <-sa.videoCh:
					sa.noteVideoFrame(len(vBox.Data))
					sa.OnVideoFrame(vBox.Data)
				}
			}
		}
		log.Println("[Agent] videoTrack and OnVideoFrame both nil, skipping video streaming")
		return
	}

	// 初始化打包器 (Pion 内部自带的工具)
	codec := sa.videoTrack.Codec().MimeType
	var payloader rtp.Payloader
	switch codec {
	case "video/H264":
		payloader = &codecs.H264Payloader{}
	case "video/H265":
		payloader = &codecs.H265Payloader{}
	default:
		log.Printf("Unsupported video codec: %s", codec)
		sa.RecordError("unsupported video codec %s", codec)
		sa.Notify("The video codec is not H264 neither H265, cannot stream video.")
		return
	}
	packetizer := rtp.NewPacketizer(
		1200, // MTU 大小，通常 1200 左右很安全
		0,    // Payload Type，Pion 会自动覆盖它，填 0 即可
		0,    // SSRC (TrackLocalStaticRTP 会自动覆盖它，填 0 即可)
		payloader,
		rtp.NewRandomSequencer(), // 随机序列号生成器
		90000,                    // 视频的基准时钟频率 (WebRTC 规定视频固定为 90kHz)
	)
	var exactRtpTimestamp uint32 = 0
	for {
		var vBox sdriver.AVBox
		select {
		case <-sa.done:
			log.Printf("[agent] video pipeline stopped for device %s", sa.config.DeviceID)
			return
		case vBox = <-sa.videoCh:
		}

		switch sa.useLocalTimestamp {
		case true:
			elapsedUs := time.Since(sa.startTime).Microseconds()
			exactRtpTimestamp = uint32((elapsedUs * 90) / 1000) // 换算为 90kHz 的 RTP 时间戳
		case false:
			exactRtpTimestamp = uint32((vBox.PTS * 90) / 1000)
		}

		packets := packetizer.Packetize(vBox.Data, 1)
		for _, p := range packets {
			p.Timestamp = exactRtpTimestamp
			if err := sa.videoTrack.WriteRTP(p); err != nil {
				// A closed peer connection is an expected condition (browser
				// refresh); it must not tear down the shared agent, which is
				// serving every other subscriber of the same device.
				sa.writeErrors.Add(1)
				sa.RecordError("write video RTP: %v", err)
				log.Printf("Failed to write video RTP packet: %v", err)
				return
			}
		}
		sa.noteVideoFrame(len(vBox.Data))
	}
}

func (sa *Agent) ServeAudioStream() {
	if sa.audioCh == nil {
		sa.RecordError("audio channel is nil")
		sa.Notify("Audio channel is nil, cannot stream audio.")
		return
	}

	if sa.audioTrack == nil {
		if sa.OnAudioFrame != nil {
			for {
				select {
				case <-sa.done:
					return
				case aBox := <-sa.audioCh:
					sa.noteAudioFrame()
					sa.OnAudioFrame(aBox.Data)
				}
			}
		}
		log.Println("[Agent] audioTrack and OnAudioFrame both nil, skipping audio streaming")
		return
	}

	packetizer := rtp.NewPacketizer(1200, 0, 0, &codecs.OpusPayloader{}, rtp.NewRandomSequencer(), 48000)

	var currentAudioRTP uint32 = 0
	var isInit bool

	for {
		var aBox sdriver.AVBox
		select {
		case <-sa.done:
			log.Printf("[agent] audio pipeline stopped for device %s", sa.config.DeviceID)
			return
		case aBox = <-sa.audioCh:
		}

		// 计算从 Agent Start() 到现在，本地服务器流逝的真实时间
		elapsedUs := time.Since(sa.startTime).Microseconds()

		// 本地真实时间换算成的理论音频 RTP
		realLocalRTP := uint32((elapsedUs * 48) / 1000)

		if !isInit {
			currentAudioRTP = realLocalRTP
			isInit = true
		} else {
			// 【防漂移机制】：计算我们的平滑时间与本地真实时钟的偏差
			diff := int64(realLocalRTP) - int64(currentAudioRTP)

			// 如果音频帧积压或晚到了超过 100ms (4800采样点)，强行重置对齐
			if diff > 4800 || diff < -4800 {
				log.Printf("Local audio drift corrected: %d samples", diff)
				currentAudioRTP = realLocalRTP // 猛拉风筝线
			}
		}

		packets := packetizer.Packetize(aBox.Data, 1)
		for _, p := range packets {
			p.Timestamp = currentAudioRTP
			if err := sa.audioTrack.WriteRTP(p); err != nil {
				// Audio is an independent channel: a failure here must never
				// stop video or control (requirement 4.5).
				sa.writeErrors.Add(1)
				sa.RecordError("write audio RTP: %v", err)
				log.Printf("Failed to write audio RTP packet: %v", err)
				return
			}
		}
		sa.noteAudioFrame()

		// 严格递增 960 (20ms)
		currentAudioRTP += 960
	}
}

func (sa *Agent) noteVideoFrame(size int) {
	sa.videoFrames.Add(1)
	sa.videoBytes.Add(uint64(size))
	n := time.Now().UnixNano()
	sa.lastVideoNano.Store(n)
	sa.firstFrameNano.CompareAndSwap(0, n)
}

func (sa *Agent) noteAudioFrame() {
	sa.audioFrames.Add(1)
	sa.lastAudioNano.Store(time.Now().UnixNano())
}
