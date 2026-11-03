package scrcpy

import (
	"encoding/binary"
	"io"
	"log"

	// "bytes"
	"webscreen/sdriver"
)

// maxControlPayload bounds the payload of one device->client control message so
// a desynchronised stream cannot make the server allocate gigabytes.
const maxControlPayload = 1 << 20 // 1 MiB

func (da *ScrcpyDriver) convertVideoFrame() {
	var headerBuf [12]byte
	header := ScrcpyFrameHeader{}
	var nalTypeF func(byte) byte
	var nalType byte

	for {
		// read frame header
		if _, err := io.ReadFull(da.videoConn, headerBuf[:]); err != nil {
			log.Println("Failed to read scrcpy frame header:", err)
			da.markDead("视频流中断")
			return
		}

		// check if it's a session packet (MSB == 1)
		if (headerBuf[0] & 0x80) != 0 {
			width := binary.BigEndian.Uint32(headerBuf[4:8])
			height := binary.BigEndian.Uint32(headerBuf[8:12])
			log.Printf("Received session packet, new size: %dx%d", width, height)
			da.updateSize(width, height)
			continue
		}

		if err := readScrcpyFrameHeader(headerBuf[:], &header); err != nil {
			log.Println("Failed to read scrcpy frame header:", err)
			da.markDead("视频帧头解析失败")
			return
		}
		// log.Println("header:", string(headerBuf[:]))

		da.LastPTS = header.PTS
		frameSize := int(header.Size)
		if frameSize <= 0 {
			continue
		}

		// 从 LinearBuffer 获取内存
		payloadBuf := da.videoBuffer.Get(frameSize)

		if _, err := io.ReadFull(da.videoConn, payloadBuf); err != nil {
			log.Println("Failed to read video frame payload:", err)
			da.markDead("视频流中断")
			return
		}

		switch da.mediaMeta.VideoCodec {
		case "h265":
			nalTypeF = func(payloadBuf byte) byte { return (payloadBuf >> 1) & 0x3F }
		case "h264":
			nalTypeF = func(payloadBuf byte) byte { return payloadBuf & 0x1F }
		default:
			log.Println("Unknown codec type for NALU parsing:", da.mediaMeta.VideoCodec)
			continue
		}
		if len(payloadBuf) < 5 {
			// Not a NAL unit we can inspect (should not happen); forward as-is
			// rather than panicking on an out-of-range index.
			da.VideoChan <- sdriver.AVBox{Data: payloadBuf, PTS: header.PTS}
			continue
		}
		nalType = nalTypeF(payloadBuf[4]) // 注意：payloadBuf 前 4 字节是起始码
		if header.IsKeyFrame {
			switch nalType {
			case 5, 19, 20, 21: // H.264 IDR / H.265 IDR_W_RADL
				da.sendWithCachedConfigFrame(da.LastPTS, payloadBuf)
				da.LastIDR = createCopy(payloadBuf[4:], "last IDR") // 去掉起始码
				continue
			case 6, 39, 40: // H.264 SEI / H.265 Prefix/Suffix SEI
				payloadBuf = PruneSEI(payloadBuf, da.mediaMeta.VideoCodec)
				da.sendWithCachedConfigFrame(da.LastPTS, payloadBuf)
				continue
			case 7, 32: // H.264 SPS / H.265 VPS
				go da.updateCache(payloadBuf, da.mediaMeta.VideoCodec)
				da.sendVideo(payloadBuf, da.LastPTS, true)
				continue
			default:
				continue
			}
		}
		switch nalType {
		case 7, 32: // H.264 SPS / H.265 VPS
			go da.updateCache(payloadBuf, da.mediaMeta.VideoCodec)
			continue
		}

		da.sendVideo(payloadBuf[4:], header.PTS, false)
	}
}

// sendVideo pushes one frame to the video channel without ever blocking
// forever: a consumer that stopped (agent closed) must not wedge the reader
// goroutine, because that connection would then never observe EOF and the
// session could never be torn down.
func (da *ScrcpyDriver) sendVideo(data []byte, pts uint64, noDuration bool) {
	select {
	case da.VideoChan <- sdriver.AVBox{Data: data, PTS: pts, NoDuration: noDuration}:
	case <-da.ctx.Done():
	}
}

func (da *ScrcpyDriver) convertAudioFrame() {
	var headerBuf [12]byte
	header := ScrcpyFrameHeader{}
	for {
		// read frame header
		if _, err := io.ReadFull(da.audioConn, headerBuf[:]); err != nil {
			log.Println("Failed to read scrcpy audio frame header:", err)
			// Audio is an independent channel: losing it must not stop video or
			// control. Mark only the audio pipeline dead.
			da.markAudioDead("音频流中断")
			return
		}
		if err := readScrcpyFrameHeader(headerBuf[:], &header); err != nil {
			log.Println("Failed to read scrcpy audio frame header:", err)
			da.markAudioDead("音频帧头解析失败")
			return
		}
		frameSize := int(header.Size)
		if frameSize <= 0 {
			continue
		}
		payloadBuf := da.audioBuffer.Get(frameSize)

		// read frame payload
		if _, err := io.ReadFull(da.audioConn, payloadBuf); err != nil {
			log.Println("Failed to read scrcpy audio frame payload:", err)
			da.markAudioDead("音频流中断")
			return
		}

		// The first audio packet is the codec configuration (OpusHead), not an
		// audio sample. Feeding it to the Opus payloader produces a garbage RTP
		// packet and audible glitches at the start of every session.
		if header.IsConfig {
			continue
		}

		select {
		case da.AudioChan <- sdriver.AVBox{Data: payloadBuf, PTS: header.PTS}:
		case <-da.ctx.Done():
			return
		}
	}
}

// transferControlMsg parses the device->client control messages.
//
// The wire format (scrcpy v5.0.1, DeviceMessageWriter.java) is:
//
//	CLIPBOARD     : [type 1][length 4][utf8 N]
//	ACK_CLIPBOARD : [type 1][sequence 8]
//	UHID_OUTPUT   : [type 1][id 2][size 2][data N]
//
// The previous implementation assumed a 5-byte [type][length] header for every
// message. After the first clipboard acknowledgement (sequence != 0) it read
// the low 4 bytes of the sequence as a length and blocked forever in ReadFull,
// silently killing the control channel.
func (da *ScrcpyDriver) transferControlMsg() {
	var typeBuf [1]byte
	for {
		if _, err := io.ReadFull(da.controlConn, typeBuf[:]); err != nil {
			log.Println("Control connection read error:", err)
			da.markDead("控制通道中断")
			return
		}

		switch typeBuf[0] {
		case DEVICE_MSG_TYPE_CLIPBOARD:
			var lenBuf [4]byte
			if _, err := io.ReadFull(da.controlConn, lenBuf[:]); err != nil {
				log.Println("Control connection read clipboard length error:", err)
				da.markDead("控制通道中断")
				return
			}
			length := binary.BigEndian.Uint32(lenBuf[:])
			if length > maxControlPayload {
				da.markDead("控制通道剪贴板长度异常")
				return
			}
			content := make([]byte, length)
			if length > 0 {
				if _, err := io.ReadFull(da.controlConn, content); err != nil {
					log.Println("Control connection read clipboard content error:", err)
					da.markDead("控制通道中断")
					return
				}
			}
			select {
			case da.ControlChan <- sdriver.ReceiveClipboardEvent{Content: content}:
			case <-da.ctx.Done():
				return
			}
		case DEVICE_MSG_TYPE_ACK_CLIPBOARD:
			// Sequence number: nothing to do with it yet, but it must be
			// consumed to keep the stream synchronised.
			var seqBuf [8]byte
			if _, err := io.ReadFull(da.controlConn, seqBuf[:]); err != nil {
				log.Println("Control connection read clipboard ack error:", err)
				da.markDead("控制通道中断")
				return
			}
		case DEVICE_MSG_TYPE_UHID_OUTPUT:
			// id(2) + size(2) + data(size)
			var hdr [4]byte
			if _, err := io.ReadFull(da.controlConn, hdr[:]); err != nil {
				log.Println("Control connection read uhid output header error:", err)
				da.markDead("控制通道中断")
				return
			}
			size := int(binary.BigEndian.Uint16(hdr[2:4]))
			if size > maxControlPayload {
				da.markDead("控制通道 UHID 输出长度异常")
				return
			}
			if size > 0 {
				if _, err := io.CopyN(io.Discard, da.controlConn, int64(size)); err != nil {
					da.markDead("控制通道中断")
					return
				}
			}
		default:
			// Without a known length the stream cannot be resynchronised.
			log.Printf("Control connection: unknown device message type %d, closing session", typeBuf[0])
			da.markDead("控制通道未知消息类型")
			return
		}
	}
}
