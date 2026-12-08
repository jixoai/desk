// VideoToolbox 4K 编码基准：验证 ADR-7 的编码器准入阈值。
//
// 用法：swiftc -O scripts/bench-video-encoder.swift -o /tmp/bench-video-encoder && /tmp/bench-video-encoder
//
// 验收标准（4K 高熵内容）：吞吐 >= 60 fps 且 p95 单帧 <= 16.6 ms。
// 不达标的 codec 不得在该宿主上启用（见 ADR-7 与 media-codec 规格）。
//
// 2026-12-08 基线（Mac mini M1 / macOS 26.2.1）：HEVC HW 77.5 fps，H.264 HW 29.1 fps（高熵）。

import Foundation
import VideoToolbox
import CoreVideo
import CoreMedia

var gDiagErrors = 0
let gRec = Recorder()

let W = 3840
let H = 2160
let FRAMES = 120
let WINDOW = 4

final class Recorder {
    private let lock = NSLock()
    private var enqueued: [Int64: Double] = [:]
    private var latencies: [Double] = []
    private var bytes = 0
    private var count = 0
    func mark(_ pts: Int64, _ ms: Double) { lock.lock(); enqueued[pts] = ms; lock.unlock() }
    func done(_ pts: Int64, _ ms: Double, _ n: Int) {
        lock.lock()
        if let start = enqueued[pts] { latencies.append(ms - start) }
        bytes += n
        count += 1
        lock.unlock()
    }
    func reset() { lock.lock(); enqueued.removeAll(); latencies.removeAll(); bytes = 0; count = 0; lock.unlock() }
    var snapshot: (lat: [Double], bytes: Int, count: Int) {
        lock.lock(); defer { lock.unlock() }
        return (latencies, bytes, count)
    }
}

func pct(_ v: [Double], _ p: Double) -> Double {
    if v.isEmpty { return 0 }
    let s = v.sorted()
    let i = min(s.count - 1, max(0, Int(Double(s.count - 1) * p)))
    return s[i]
}

func listEncoders() {
    var list: CFArray?
    let st = VTCopyVideoEncoderList(nil, &list)
    guard st == noErr, let arr = list as? [[String: Any]] else { return }
    print("=== VideoToolbox encoders on this machine ===")
    for e in arr {
        let ct = (e[kVTVideoEncoderList_CodecType as String] as? NSNumber)?.uint32Value ?? 0
        let dn = e[kVTVideoEncoderList_DisplayName as String] as? String ?? "?"
        let hw = (e[kVTVideoEncoderList_IsHardwareAccelerated as String] as? NSNumber)?.boolValue ?? false
        let id = e[kVTVideoEncoderList_EncoderID as String] as? String ?? ""
        let fourcc = String(format: "%c%c%c%c", (ct >> 24) & 255, (ct >> 16) & 255, (ct >> 8) & 255, ct & 255)
        print(String(format: "  %-38@ [%@] hw=%@ id=%@", dn, fourcc, hw ? "YES" : "no ", id))
    }
}

func setProp(_ s: VTCompressionSession, _ key: CFString, _ value: Any) {
    let st = VTSessionSetProperty(s, key: key, value: value as AnyObject)
    if st != noErr { print("    warn: set \(key) -> \(st)") }
}

// Pre-generated high-entropy plane; each frame memcpy's it at a rotating
// offset so consecutive frames carry real motion instead of repeating.
let gNoise: [UInt8] = {
    var seed: UInt64 = 0x9E3779B97F4A7C15
    var out = [UInt8](repeating: 0, count: 24 * 1024 * 1024)
    for i in 0..<out.count {
        seed = seed &* 6364136223846793005 &+ 1442695040888963407
        out[i] = UInt8(truncatingIfNeeded: seed >> 33)
    }
    return out
}()

func fillFrame(_ buf: CVPixelBuffer, _ frame: Int) {
    CVPixelBufferLockBaseAddress(buf, [])
    defer { CVPixelBufferUnlockBaseAddress(buf, []) }
    let noiseCount = gNoise.count
    let off = (frame &* 104729) % noiseCount
    for plane in 0..<2 {
        guard let base = CVPixelBufferGetBaseAddressOfPlane(buf, plane) else { continue }
        let stride = CVPixelBufferGetBytesPerRowOfPlane(buf, plane)
        let ph = CVPixelBufferGetHeightOfPlane(buf, plane)
        let used = stride * ph
        let dst = base.assumingMemoryBound(to: UInt8.self)
        gNoise.withUnsafeBufferPointer { src in
            var written = 0
            while written < used {
                var srcStart = (off + written) % noiseCount
                let chunk = min(noiseCount - srcStart, used - written)
                memcpy(dst + written, src.baseAddress! + srcStart, chunk)
                written += chunk
                srcStart = 0
            }
        }
    }
}

func bench(label: String, codec: CMVideoCodecType, requireHW: Bool) {
    var session: VTCompressionSession?
    var spec: [String: Any] = [:]
    if requireHW {
        spec[kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder as String] = true
        spec[kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder as String] = true
    }
    gRec.reset()
    let st = VTCompressionSessionCreate(
        allocator: kCFAllocatorDefault, width: Int32(W), height: Int32(H), codecType: codec,
        encoderSpecification: spec.isEmpty ? nil : (spec as CFDictionary),
        imageBufferAttributes: nil, compressedDataAllocator: nil,
        outputCallback: nil,
        refcon: nil, compressionSessionOut: &session)
    guard st == noErr, let s = session else {
        print(String(format: "%-28@ create FAILED (%d)%@", label, st, requireHW ? " [hardware required]" : ""))
        return
    }
    setProp(s, kVTCompressionPropertyKey_RealTime, true)
    setProp(s, kVTCompressionPropertyKey_AllowFrameReordering, false)
    setProp(s, kVTCompressionPropertyKey_ExpectedFrameRate, 60)
    setProp(s, kVTCompressionPropertyKey_AverageBitRate, 40_000_000)
    setProp(s, kVTCompressionPropertyKey_MaxKeyFrameInterval, 120)
    if codec == kCMVideoCodecType_HEVC {
        setProp(s, kVTCompressionPropertyKey_ProfileLevel, kVTProfileLevel_HEVC_Main_AutoLevel)
    } else {
        setProp(s, kVTCompressionPropertyKey_ProfileLevel, kVTProfileLevel_H264_High_AutoLevel)
    }
    VTCompressionSessionPrepareToEncodeFrames(s)

    let attrs: [String: Any] = [kCVPixelBufferIOSurfacePropertiesKey as String: [:]]
    var buffers: [CVPixelBuffer] = []
    for _ in 0..<WINDOW {
        var pb: CVPixelBuffer?
        CVPixelBufferCreate(kCFAllocatorDefault, W, H, kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange, attrs as CFDictionary, &pb)
        if let pb = pb { buffers.append(pb) }
    }
    guard buffers.count == WINDOW else { print("\(label): pixel buffer alloc failed"); return }

    let window = DispatchSemaphore(value: WINDOW)
    let finished = DispatchSemaphore(value: 0)
    var delivered = 0
    let wall0 = Double(DispatchTime.now().uptimeNanoseconds) / 1e6

    for i in 0..<FRAMES {
        window.wait()
        let buf = buffers[i % WINDOW]
        fillFrame(buf, i)
        let pts = Int64(i)
        gRec.mark(pts, Double(DispatchTime.now().uptimeNanoseconds) / 1e6)
        let st2 = VTCompressionSessionEncodeFrame(
            s, imageBuffer: buf,
            presentationTimeStamp: CMTime(value: pts, timescale: 60),
            duration: CMTime(value: 1, timescale: 60),
            frameProperties: nil, infoFlagsOut: nil
        ) { status, _, sb in
            let now = Double(DispatchTime.now().uptimeNanoseconds) / 1e6
            if status != noErr {
                if gDiagErrors < 3 { gDiagErrors += 1; FileHandle.standardError.write("    cb status=\(status)\n".data(using: .utf8)!) }
            } else if let sb = sb {
                gRec.done(pts, now, CMSampleBufferGetTotalSampleSize(sb))
            }
            window.signal()
            delivered += 1
            if delivered >= FRAMES { finished.signal() }
        }
        if st2 != noErr {
            print("\(label): encode failed at \(i) -> \(st2)")
            window.signal(); break
        }
    }
    let waited = finished.wait(timeout: .now() + 20)
    if waited != .success { print("    (timeout: delivered=\(delivered)/\(FRAMES))") }
    let wall1 = Double(DispatchTime.now().uptimeNanoseconds) / 1e6
    VTCompressionSessionCompleteFrames(s, untilPresentationTimeStamp: .positiveInfinity)

    let snap = gRec.snapshot
    let elapsed = wall1 - wall0
    let fps = snap.count > 0 ? Double(snap.count) / (elapsed / 1000.0) : 0
    print(String(format: "%-30@ frames=%3d  wall=%7.1fms  throughput=%6.1f fps  lat avg=%5.2f p50=%5.2f p95=%5.2f max=%6.2f ms  kbps=%6.0f",
        label, snap.count, elapsed, fps,
        snap.lat.reduce(0, +) / Double(max(1, snap.lat.count)),
        pct(snap.lat, 0.50), pct(snap.lat, 0.95), snap.lat.max() ?? 0,
        Double(snap.bytes) * 8 / (elapsed / 1000.0) / 1000.0))
}

print("machine: \(ProcessInfo.processInfo.processorCount) cores, \(ProcessInfo.processInfo.operatingSystemVersionString)")
listEncoders()
print("=== 4K (\(W)x\(H)) encode benchmarks, realtime, no B-frames, 40 Mbps, window=\(WINDOW) ===")
bench(label: "HEVC  hardware-required", codec: kCMVideoCodecType_HEVC, requireHW: true)
bench(label: "H.264 hardware-required", codec: kCMVideoCodecType_H264, requireHW: true)
bench(label: "HEVC  auto", codec: kCMVideoCodecType_HEVC, requireHW: false)
bench(label: "H.264 auto", codec: kCMVideoCodecType_H264, requireHW: false)
