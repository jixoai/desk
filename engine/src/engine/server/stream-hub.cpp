#include "stream-hub.hpp"
#include <algorithm>
#include <tuple>
#include <utility>

namespace relay {
namespace {
template <typename T>
T nextNonZero(T& value) {
  if (!++value) ++value;
  return value;
}

bool healthyRtcController(const StreamHub::Subscriber& sub, uint64_t now_us) {
  return sub.sinks.frame && sub.role != SubscriberRole::watch && sub.flow.acknowledged &&
      !sub.flow.paused(now_us) && !sub.flow.timedOut(now_us);
}

void dropOldestRtcFrame(FlowControl& flow) {
  flow.bytes -= flow.frames.front().bytes;
  flow.frames.pop_front();
}

bool videoActive(ViewerState state) {
  return state == ViewerState::awaiting_idr || state == ViewerState::streaming || state == ViewerState::closing;
}
}  // namespace

const char* hubStateName(HubState state) {
  switch (state) {
    case HubState::stopped: return "stopped";
    case HubState::idle: return "idle";
    case HubState::streaming: return "streaming";
    case HubState::failed: return "failed";
  }
  return "unknown";
}

const char* viewerStateName(ViewerState state) {
  switch (state) {
    case ViewerState::disconnected: return "disconnected";
    case ViewerState::awaiting_idr: return "awaiting_idr";
    case ViewerState::streaming: return "streaming";
    case ViewerState::suspended: return "suspended";
    case ViewerState::closing: return "closing";
  }
  return "unknown";
}

StreamHub::StreamHub(std::vector<CaptureSettings> settings, CaptureSourceFactory factory, WakeCallback wake,
                     EncoderFactories encoder_factories)
    : settings_(settings.empty() ? CaptureSettings{} : settings.front()), wake_(std::move(wake)) {
  if (settings.empty()) settings.emplace_back();
  for (size_t lane = 0; lane < settings.size(); ++lane) {
    auto entry = std::make_unique<VideoLane>();
    entry->settings = settings[lane];
    entry->codec = entry->settings.codec == "hevc"  ? VideoCodec::hevc
                 : entry->settings.codec == "av1"   ? VideoCodec::av1
                                                    : VideoCodec::h264;
    // Each lane owns a capture source so the hardware encodes both codecs concurrently.
    CaptureSourceFactory lane_factory = factory;
    EncoderFactories lane_factories = encoder_factories;
    entry->capture = std::make_unique<CaptureEncoder>(
        [this, lane](std::shared_ptr<const EncodedFrame> frame) { return onFrame(lane, std::move(frame)); },
        entry->settings, std::move(lane_factory),
        [this, lane](uint32_t gen, CursorImage&& cursor) { onCursor(lane, gen, std::move(cursor)); },
        std::move(lane_factories));
    lanes_.push_back(std::move(entry));
  }
}

StreamHub::StreamHub(CaptureSettings settings, CaptureSourceFactory factory, WakeCallback wake,
                     EncoderFactories encoder_factories)
    : StreamHub(std::vector<CaptureSettings>{std::move(settings)}, std::move(factory), std::move(wake),
                std::move(encoder_factories)) {}

StreamHub::~StreamHub() { stop(); }

bool StreamHub::start(std::string& error) {
  for (auto& lane : lanes_) {
    if (!lane->capture->start(error)) {
      std::lock_guard<std::mutex> lock(mutex_);
      state_ = HubState::failed;
      return false;
    }
  }
  std::lock_guard<std::mutex> lock(mutex_);
  state_ = HubState::idle;
  return true;
}

void StreamHub::stop() {
  stopAudio();
  std::vector<uint32_t> old_gens;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    for (auto& lane : lanes_) {
      old_gens.push_back(lane->generation);
      lane->generation = 0;
      lane->last_sequence = 0;
      lane->driver_id = 0;
    }
    last_non_controller_idr_us_ = 0;
    for (auto& sub : subscribers_) {
      sub->state = ViewerState::disconnected;
      resetVideoLocked(*sub);
      sub->sinks = {};
    }
    subscribers_.clear();
    state_ = HubState::stopped;
  }
  for (size_t lane = 0; lane < lanes_.size(); ++lane) {
    if (lane < old_gens.size() && old_gens[lane]) lanes_[lane]->capture->endSession(old_gens[lane]);
    lanes_[lane]->capture->stop();
  }
}

VideoLane& StreamHub::laneFor(const Subscriber& sub) {
  return *lanes_[std::min(sub.lane, lanes_.size() - 1)];
}

const VideoLane& StreamHub::laneFor(const Subscriber& sub) const {
  return *lanes_[std::min(sub.lane, lanes_.size() - 1)];
}

size_t StreamHub::laneIndexFor(VideoCodec codec) const {
  for (size_t lane = 0; lane < lanes_.size(); ++lane) {
    if (lanes_[lane]->codec == codec) return lane;
  }
  return 0;
}

void StreamHub::resetVideoLocked(Subscriber& sub) {
  sub.awaiting_idr_since_us = 0;
  sub.pending.clear();
  sub.pending_cursor.reset();
  sub.flow.reset();
  sub.wire_to_encoder_seq.clear();
}

uint64_t StreamHub::driverIdLocked(size_t lane, uint64_t now_us) const {
  uint64_t healthy_rtc_controller = 0;
  uint64_t healthy_streaming_watch = 0;
  uint64_t healthy_watch = 0;
  uint64_t fallback_rtc = 0;
  uint64_t fallback_watch = 0;
  for (const auto& sub : subscribers_) {
    if (!sub || sub->lane != lane || !videoActive(sub->state) || sub->failed) continue;
    if (sub->sinks.frame) {
      if (!healthy_rtc_controller && healthyRtcController(*sub, now_us)) healthy_rtc_controller = sub->id;
      if (!fallback_rtc) fallback_rtc = sub->id;
    } else if (sub->role == SubscriberRole::controller) {
      return sub->id;
    } else if (sub->role == SubscriberRole::watch) {
      if (!fallback_watch) fallback_watch = sub->id;
      const bool blocked = sub->flow.paused(now_us) || sub->flow.timedOut(now_us) ||
                           sub->flow.frames.size() >= sub->flow.window;
      if (!blocked) {
        if (!healthy_watch) healthy_watch = sub->id;
        if (sub->state == ViewerState::streaming && !healthy_streaming_watch) healthy_streaming_watch = sub->id;
      }
    }
  }
  if (healthy_rtc_controller) return healthy_rtc_controller;
  if (healthy_streaming_watch) return healthy_streaming_watch;
  if (healthy_watch) return healthy_watch;
  if (fallback_rtc) return fallback_rtc;
  return fallback_watch;
}

void StreamHub::dropUnsentLocked(Subscriber& sub) {
  while (!sub.pending.empty()) {
    const uint32_t dropped_seq = sub.pending.back().sequence;
    sub.pending.pop_back();
    if (!sub.flow.frames.empty() && !sub.flow.frames.back().sent &&
        sub.flow.frames.back().sequence == dropped_seq) {
      sub.flow.bytes -= sub.flow.frames.back().bytes;
      sub.flow.frames.pop_back();
    }
    if (!sub.wire_to_encoder_seq.empty() && sub.wire_to_encoder_seq.back().first == dropped_seq) {
      sub.wire_to_encoder_seq.pop_back();
    }
    if (sub.wire_sequence == dropped_seq) {
      --sub.wire_sequence;
      sub.flow.last_encoded = sub.wire_sequence;
    }
  }
}

void StreamHub::pushDriverFlowLocked(size_t lane, uint64_t now_us, uint64_t driver_id, uint32_t& enc_gen,
                                     unsigned& window, uint64_t& bitrate, bool& paused, uint64_t& admit_until,
                                     bool& should_push) const {
  should_push = false;
  const auto& target_lane = *lanes_[lane];
  if (state_ != HubState::streaming || !target_lane.generation || !driver_id) return;
  for (const auto& sub : subscribers_) {
    if (sub->id != driver_id) continue;
    enc_gen = target_lane.generation;
    if (sub->sinks.frame && !healthyRtcController(*sub, now_us)) {
      window = 4;
      bitrate = settings_.start_bitrate;
      paused = false;
      admit_until = 0;
    } else {
      window = sub->flow.window;
      bitrate = sub->flow.frameBitrate();
      paused = sub->flow.paused(now_us);
      const bool inflight = !sub->flow.frames.empty();
      admit_until = inflight && sub->flow.transport_available
          ? sub->flow.frames.front().captured_us + sub->flow.transportAgeLimitUs()
          : 0;
    }
    should_push = true;
    return;
  }
}

StreamHub::VideoExit StreamHub::videoExitLocked(size_t lane, uint64_t now_us, uint64_t prev_driver) {
  VideoExit exit;
  auto& target = *lanes_[lane];
  bool video_remains = false;
  for (const auto& other : subscribers_) {
    if (other && other->lane == lane && videoActive(other->state)) {
      video_remains = true;
      break;
    }
  }
  if (!video_remains) {
    if (target.generation) {
      exit.end_generation = target.generation;
      exit.end_session = true;
      target.generation = 0;
      target.last_sequence = 0;
      target.driver_id = 0;
    }
    bool any_other_lane = false;
    for (const auto& other : subscribers_) {
      if (other && videoActive(other->state)) any_other_lane = true;
    }
    if (!any_other_lane && state_ == HubState::streaming) state_ = HubState::idle;
    return exit;
  }
  const uint64_t next_driver = driverIdLocked(lane, now_us);
  target.driver_id = next_driver;
  if (next_driver != prev_driver && target.last_sequence > 0) {
    exit.ack_generation = target.generation;
    exit.ack_sequence = target.last_sequence;
  }
  pushDriverFlowLocked(lane, now_us, next_driver, exit.flow_generation, exit.window, exit.bitrate, exit.paused,
                       exit.admit_until, exit.push_flow);
  return exit;
}

void StreamHub::applyVideoExit(size_t lane, const VideoExit& exit) {
  auto& capture = *lanes_[lane]->capture;
  if (exit.end_session) {
    if (exit.end_generation) capture.endSession(exit.end_generation);
    return;
  }
  if (exit.ack_generation && exit.ack_sequence) {
    capture.acknowledge(exit.ack_generation, exit.ack_sequence);
  }
  if (exit.push_flow) {
    capture.setFlowControl(exit.flow_generation, exit.window, exit.bitrate, exit.paused, exit.admit_until);
  }
}

std::shared_ptr<StreamHub::Subscriber> StreamHub::attach(SubscriberRole role, uint32_t viewer_generation,
                                                         bool clipboard_notices, SubscriberSinks sinks,
                                                         Tracks tracks, VideoCodec codec) {
  auto sub = std::make_shared<Subscriber>();
  sub->lane = laneIndexFor(codec);
  sub->role = role;
  sub->state = ViewerState::suspended;
  sub->generation = viewer_generation;
  sub->clipboard_notices = clipboard_notices;
  sub->sinks = std::move(sinks);
  sub->audio_format = tracks.audio;
  sub->audio = tracks.audio;
  sub->attached_us = steadyMicros();
  sub->flow.configure(settings_.min_bitrate, settings_.start_bitrate, settings_.max_bitrate, settings_.fps);

  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (state_ == HubState::stopped || state_ == HubState::failed) return nullptr;
    sub->id = ++next_subscriber_id_;
    subscribers_.push_back(sub);
  }
  if (tracks.video) resumeVideoAt(sub, sub->attached_us);
  if (tracks.audio != AudioFormat::none) reconcileAudioOutput();
  return sub;
}

void StreamHub::detach(uint64_t subscriber_id) {
  VideoExit exit;
  size_t exit_lane = 0;
  bool had_audio = false;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    const uint64_t now = steadyMicros();
    for (auto it = subscribers_.begin(); it != subscribers_.end(); ++it) {
      if ((*it)->id != subscriber_id) continue;
      const size_t lane = (*it)->lane;
      const uint64_t prev_driver = lanes_[lane]->driver_id;
      if (videoActive((*it)->state)) dropUnsentLocked(**it);
      had_audio = (*it)->audio != AudioFormat::none;
      (*it)->state = ViewerState::disconnected;
      resetVideoLocked(**it);
      (*it)->sinks = {};
      subscribers_.erase(it);
      exit_lane = lane;
      exit = videoExitLocked(lane, now, prev_driver);
      break;
    }
  }
  applyVideoExit(exit_lane, exit);
  if (had_audio) reconcileAudioOutput();
}

void StreamHub::suspendVideo(const std::shared_ptr<Subscriber>& sub) {
  if (!sub) return;
  VideoExit exit;
  size_t exit_lane = 0;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (sub->state != ViewerState::awaiting_idr && sub->state != ViewerState::streaming) return;
    const uint64_t now = steadyMicros();
    exit_lane = sub->lane;
    const uint64_t prev_driver = lanes_[exit_lane]->driver_id;
    dropUnsentLocked(*sub);
    resetVideoLocked(*sub);
    sub->last_write_cursor = false;
    sub->flow.last_encoded = sub->wire_sequence;
    sub->state = ViewerState::suspended;
    exit = videoExitLocked(exit_lane, now, prev_driver);
  }
  applyVideoExit(exit_lane, exit);
}

void StreamHub::resumeVideo(const std::shared_ptr<Subscriber>& sub) { resumeVideoAt(sub, steadyMicros()); }

void StreamHub::resumeVideoAt(const std::shared_ptr<Subscriber>& sub, uint64_t now) {
  if (!sub) return;
  bool start_session = false;
  bool request_idr = false;
  uint32_t enc_gen = 0;
  uint32_t ack_enc_gen = 0, ack_enc_seq = 0;
  unsigned window = 1;
  uint64_t bitrate = settings_.start_bitrate, admit_until = 0;
  bool paused = false, push_flow = false;

  size_t lane_index = 0;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (sub->state != ViewerState::suspended) return;
    if (state_ != HubState::idle && state_ != HubState::streaming) return;
    lane_index = sub->lane;
    auto& lane = *lanes_[lane_index];
    const uint64_t prev_driver = lane.driver_id;
    sub->state = ViewerState::awaiting_idr;
    sub->awaiting_idr_since_us = now;
    sub->keyframe_requested_us = now;
    const uint64_t next_driver = driverIdLocked(lane_index, now);
    lane.driver_id = next_driver;
    if (lane.generation) {
      state_ = HubState::streaming;
      enc_gen = lane.generation;
      request_idr = true;
      if (next_driver != prev_driver && lane.last_sequence > 0) {
        ack_enc_gen = lane.generation;
        ack_enc_seq = lane.last_sequence;
      }
    } else {
      state_ = HubState::streaming;
      enc_gen = nextNonZero(lane.generation);
      lane.last_sequence = 0;
      start_session = true;
    }
    pushDriverFlowLocked(lane_index, now, next_driver, enc_gen, window, bitrate, paused, admit_until, push_flow);
  }

  auto& capture = *lanes_[lane_index]->capture;
  if (start_session) {
    capture.beginSession(enc_gen);
  } else {
    if (ack_enc_gen && ack_enc_seq) {
      capture.acknowledge(ack_enc_gen, ack_enc_seq);
    }
    if (request_idr) {
      capture.requestKeyframe();
    }
  }
  if (push_flow) {
    capture.setFlowControl(enc_gen, window, bitrate, paused, admit_until);
  }
}

bool StreamHub::onFrame(size_t lane_index, std::shared_ptr<const EncodedFrame> frame) {
  VideoLane& lane = *lanes_[lane_index];
  bool ack_now = false;
  uint32_t ack_gen = 0, ack_seq = 0;
  uint32_t flow_gen = 0;
  unsigned window = 1;
  uint64_t bitrate = settings_.start_bitrate, admit_until = 0;
  bool paused = false, push_flow = false;
  std::vector<std::tuple<RtcSink, uint32_t, uint32_t>> rtc_deliveries;
  bool notify_ws = false;

  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (state_ != HubState::streaming || frame->generation != lane.generation) return false;
    const uint64_t now = steadyMicros();
    const uint64_t prev_driver = lane.driver_id;
    const uint64_t driver_id = driverIdLocked(lane_index, now);
    if (driver_id != prev_driver) {
      lane.driver_id = driver_id;
      ack_now = lane.last_sequence > 0;
      ack_gen = frame->generation;
      ack_seq = lane.last_sequence;
      pushDriverFlowLocked(lane_index, now, driver_id, flow_gen, window, bitrate, paused, admit_until, push_flow);
    }

    lane.last_sequence = frame->sequence;
    bool driver_enqueued = false;
    for (auto& sub : subscribers_) {
      if (!sub || sub->lane != lane_index || !videoActive(sub->state) || sub->failed) continue;
      if (sub->sinks.frame) {
        if (sub->state == ViewerState::awaiting_idr) {
          if (!frame->keyframe) continue;
          sub->state = ViewerState::streaming;
          sub->awaiting_idr_since_us = 0;
        }
        const uint32_t wire_seq = ++sub->wire_sequence;
        sub->wire_to_encoder_seq.emplace_back(wire_seq, frame->sequence);
        if (sub->wire_to_encoder_seq.size() > FlowControl::max_frames) sub->wire_to_encoder_seq.pop_front();
        const size_t bytes = std::clamp<size_t>(frame->annex_b.size(), 1, FlowControl::max_bytes);
        while (!sub->flow.enqueue(wire_seq, bytes, frame->pts_us, now) && !sub->flow.frames.empty()) {
          dropOldestRtcFrame(sub->flow);
        }
        sub->flow.sent(wire_seq, now);
        rtc_deliveries.emplace_back(sub->sinks.frame, sub->generation, wire_seq);
        if (sub->id == driver_id && healthyRtcController(*sub, now)) driver_enqueued = true;
        continue;
      }

      if (sub->state == ViewerState::awaiting_idr && !frame->keyframe) continue;
      const uint32_t next_seq = sub->wire_sequence + 1;
      if (!sub->flow.enqueue(next_seq, frame->annex_b.size(), frame->pts_us, now)) {
        if (sub->id == driver_id && sub->role == SubscriberRole::controller) {
          sub->failed = true;
          sub->state = ViewerState::closing;
          notify_ws = true;
        } else {
          dropUnsentLocked(*sub);
          sub->state = ViewerState::awaiting_idr;
          sub->awaiting_idr_since_us = now;
        }
        continue;
      }

      sub->wire_sequence = next_seq;
      sub->state = ViewerState::streaming;
      sub->awaiting_idr_since_us = 0;
      sub->wire_to_encoder_seq.emplace_back(next_seq, frame->sequence);
      sub->pending.push_back(ViewerPacket{next_seq, frame});
      notify_ws = true;
      if (sub->id == driver_id) driver_enqueued = true;
    }

    if (!driver_enqueued) {
      ack_now = true;
      ack_gen = frame->generation;
      ack_seq = frame->sequence;
    }
  }

  for (const auto& [sink, generation, sequence] : rtc_deliveries) sink(frame, generation, sequence);
  auto& capture = *lane.capture;
  if (ack_now) capture.acknowledge(ack_gen, ack_seq);
  if (push_flow) capture.setFlowControl(flow_gen, window, bitrate, paused, admit_until);
  if (notify_ws && wake_) wake_();
  return true;
}

void StreamHub::onCursor(size_t lane_index, uint32_t encoder_gen, CursorImage&& cursor) {
  std::vector<std::pair<uint32_t, decltype(SubscriberSinks::cursor)>> rtc_deliveries;
  bool notify_ws = false;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (state_ != HubState::streaming || encoder_gen != lanes_[lane_index]->generation) return;
    for (auto& sub : subscribers_) {
      if (!sub || sub->lane != lane_index || !videoActive(sub->state) || sub->failed) continue;
      if (sub->sinks.frame) {
        if (sub->sinks.cursor) rtc_deliveries.emplace_back(sub->generation, sub->sinks.cursor);
      } else {
        sub->pending_cursor = cursor;
        notify_ws = true;
      }
    }
  }
  for (const auto& [generation, sink] : rtc_deliveries) sink(generation, cursor);
  if (notify_ws && wake_) wake_();
}

void StreamHub::notifyClipboard() {
  std::vector<std::pair<uint32_t, decltype(SubscriberSinks::clipboard)>> rtc_deliveries;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    for (const auto& sub : subscribers_) {
      if (!sub || !sub->clipboard_notices || sub->state == ViewerState::disconnected ||
          sub->state == ViewerState::closing || sub->failed) continue;
      if (sub->sinks.frame) {
        if (sub->sinks.clipboard) rtc_deliveries.emplace_back(sub->generation, sub->sinks.clipboard);
      } else {
        sub->clipboard_pending = true;
      }
    }
  }
  for (const auto& [generation, sink] : rtc_deliveries) sink(generation);
  if (wake_) wake_();
}

void StreamHub::updateFlow(const std::shared_ptr<Subscriber>& sub, uint64_t now_us,
                           const std::optional<FlowControl::TransportSample>& sample,
                           unsigned& out_window, uint64_t& out_deadline_us, uint32_t& out_lowat) {
  uint32_t enc_gen = 0;
  uint32_t ack_enc_gen = 0, ack_enc_seq = 0;
  unsigned window = 1;
  uint64_t bitrate = settings_.start_bitrate, admit_until = 0;
  bool paused = false, push_flow = false, request_idr = false;
  size_t lane_index_for_exit = 0;

  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (!sub || sub->state == ViewerState::disconnected || sub->state == ViewerState::suspended) {
      out_window = 1;
      out_deadline_us = 0;
      out_lowat = 0;
      return;
    }
    if (sample && !sub->sinks.frame) sub->flow.sampleTransport(*sample, now_us);
    else sub->flow.clearTransport();
    sub->flow.update(now_us);
    out_window = sub->flow.window;
    out_lowat = sub->flow.notsentLowat();
    out_deadline_us = sub->flow.serviceDeadlineUs(now_us, sub->flow_timer_due_us);
    if (sub->state == ViewerState::awaiting_idr && sub->awaiting_idr_since_us) {
      const uint64_t idr_due = sub->awaiting_idr_since_us + FlowControl::timeout_us;
      out_deadline_us = out_deadline_us ? std::min(out_deadline_us, idr_due) : idr_due;
      if (sub->keyframe_requested_us < sub->awaiting_idr_since_us &&
          now_us - std::min(now_us, last_non_controller_idr_us_) >= 2000000 &&
          now_us - std::min(now_us, sub->keyframe_requested_us) >= 2000000) {
        sub->keyframe_requested_us = now_us;
        last_non_controller_idr_us_ = now_us;
        request_idr = true;
      }
    }
    const size_t lane_index = std::min(sub->lane, lanes_.size() - 1);
    auto& lane = *lanes_[lane_index];
    const uint64_t next_driver = driverIdLocked(lane_index, now_us);
    if (next_driver != lane.driver_id) {
      lane.driver_id = next_driver;
      if (state_ == HubState::streaming && lane.last_sequence > 0) {
        ack_enc_gen = lane.generation;
        ack_enc_seq = lane.last_sequence;
      }
      pushDriverFlowLocked(lane_index, now_us, next_driver, enc_gen, window, bitrate, paused, admit_until, push_flow);
    } else if (sub->id == lane.driver_id) {
      if (sub->sinks.frame && !healthyRtcController(*sub, now_us) && state_ == HubState::streaming) {
        ack_enc_gen = lane.generation;
        ack_enc_seq = lane.last_sequence;
      }
      pushDriverFlowLocked(lane_index, now_us, lane.driver_id, enc_gen, window, bitrate, paused, admit_until, push_flow);
    }
    lane_index_for_exit = lane_index;
  }

  auto& capture = *lanes_[lane_index_for_exit]->capture;
  if (ack_enc_gen && ack_enc_seq) {
    capture.acknowledge(ack_enc_gen, ack_enc_seq);
  }
  if (push_flow) {
    capture.setFlowControl(enc_gen, window, bitrate, paused, admit_until);
  }
  if (request_idr) capture.requestKeyframe();
}

bool StreamHub::acknowledge(const std::shared_ptr<Subscriber>& sub, uint32_t viewer_generation, uint32_t sequence,
                            uint64_t now_us, uint64_t wait_us) {
  bool accepted = false;
  size_t lane_index_for_exit = 0;
  uint32_t ack_enc_gen = 0, ack_enc_seq = 0;
  uint32_t flow_gen = 0;
  unsigned window = 1;
  uint64_t bitrate = settings_.start_bitrate, admit_until = 0;
  bool paused = false, push_flow = false;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (!sub || sub->state == ViewerState::disconnected || sub->state == ViewerState::suspended ||
        sub->generation != viewer_generation || !sequence) return false;
    if (sub->sinks.frame) {
      const auto it = std::find_if(sub->flow.frames.begin(), sub->flow.frames.end(), [sequence](const auto& frame) {
        return frame.sequence == sequence && frame.sent;
      });
      if (it == sub->flow.frames.end()) return false;
      while (sub->flow.frames.front().sequence != sequence) dropOldestRtcFrame(sub->flow);
    }
    accepted = sub->flow.ack(sequence, now_us, wait_us);
    if (accepted) {
      uint32_t mapped = 0;
      while (!sub->wire_to_encoder_seq.empty() && sub->wire_to_encoder_seq.front().first <= sequence) {
        mapped = sub->wire_to_encoder_seq.front().second;
        sub->wire_to_encoder_seq.pop_front();
      }
      const size_t lane_index = std::min(sub->lane, lanes_.size() - 1);
      auto& lane = *lanes_[lane_index];
      const uint64_t next_driver = driverIdLocked(lane_index, now_us);
      lane_index_for_exit = lane_index;
      if (next_driver != lane.driver_id) {
        lane.driver_id = next_driver;
        if (state_ == HubState::streaming && lane.last_sequence > 0) {
          ack_enc_gen = lane.generation;
          ack_enc_seq = lane.last_sequence;
        }
        pushDriverFlowLocked(lane_index, now_us, next_driver, flow_gen, window, bitrate, paused, admit_until, push_flow);
      } else if (sub->id == lane.driver_id && mapped > 0) {
        ack_enc_gen = lane.generation;
        ack_enc_seq = mapped;
        if (sub->sinks.frame) pushDriverFlowLocked(lane_index, now_us, lane.driver_id, flow_gen, window, bitrate, paused, admit_until, push_flow);
      }
    }
  }
  auto& capture = *lanes_[lane_index_for_exit]->capture;
  if (ack_enc_gen && ack_enc_seq) {
    capture.acknowledge(ack_enc_gen, ack_enc_seq);
  }
  if (push_flow) {
    capture.setFlowControl(flow_gen, window, bitrate, paused, admit_until);
  }
  return accepted;
}

void StreamHub::requestKeyframe() {
  for (auto& lane : lanes_) lane->capture->requestKeyframe();
}

bool StreamHub::popOutbound(const std::shared_ptr<Subscriber>& sub, std::optional<ViewerPacket>& packet,
                            std::optional<CursorImage>& cursor, bool& failed, bool& more_pending) {
  packet.reset();
  cursor.reset();
  failed = false;
  more_pending = false;
  std::lock_guard<std::mutex> lock(mutex_);
  if (!sub || sub->state == ViewerState::disconnected) {
    failed = true;
    return false;
  }
  if (sub->state == ViewerState::suspended) return false;
  if (sub->failed) {
    failed = true;
    return false;
  }
  if (sub->last_sent_sequence && sub->pending_cursor && (!sub->last_write_cursor || sub->pending.empty())) {
    cursor = std::move(sub->pending_cursor);
    sub->pending_cursor.reset();
    sub->last_write_cursor = true;
    more_pending = !sub->pending.empty() || sub->pending_cursor.has_value();
    return true;
  }
  if (sub->pending.empty()) return false;
  packet = std::move(sub->pending.front());
  sub->pending.pop_front();
  sub->last_write_cursor = false;
  more_pending = !sub->pending.empty() || sub->pending_cursor.has_value();
  return true;
}

bool StreamHub::markSent(const std::shared_ptr<Subscriber>& sub, uint32_t sequence, uint64_t now_us) {
  std::lock_guard<std::mutex> lock(mutex_);
  if (!sub || sub->state == ViewerState::disconnected) return false;
  return sub->flow.sent(sequence, now_us);
}

bool StreamHub::timedOut(const std::shared_ptr<Subscriber>& sub, uint64_t now_us) const {
  const auto& lane = lanes_[std::min(sub->lane, lanes_.size() - 1)];
  if (!lane->capture->error().empty()) return true;
  std::lock_guard<std::mutex> lock(mutex_);
  if (!sub) return true;
  if (sub->state == ViewerState::suspended) return sub->failed;
  if (sub->state == ViewerState::awaiting_idr && sub->awaiting_idr_since_us &&
      now_us >= sub->awaiting_idr_since_us + FlowControl::timeout_us) {
    return true;
  }
  return sub->failed || sub->flow.timedOut(now_us);
}

std::string StreamHub::metricsFor(const std::shared_ptr<Subscriber>& sub, uint64_t now_us) const {
  std::lock_guard<std::mutex> lock(mutex_);
  const FlowControl* f = sub ? &sub->flow : nullptr;
  FlowControl idle;
  if (!f) {
    idle.configure(settings_.min_bitrate, settings_.start_bitrate, settings_.max_bitrate, settings_.fps);
    f = &idle;
  }
  return ",\"inflight_frames\":" + std::to_string(f->frames.size()) +
      ",\"inflight_bytes\":" + std::to_string(f->bytes) +
      ",\"window_frames\":" + std::to_string(f->window) +
      ",\"target_bitrate_bps\":" + std::to_string(f->target_bitrate) +
      ",\"min_rtt_ms\":" + std::to_string(f->transport.min_rtt_us / 1000.0) +
      ",\"delivery_rate_bps\":" + std::to_string(f->delivery_rate_bps) +
      ",\"notsent_bytes\":" + std::to_string(f->transport.notsent_bytes) +
      ",\"sender_queue_ms\":" + std::to_string(f->senderQueueUs() / 1000.0) +
      ",\"retrans\":" + std::to_string(f->transport.total_retrans) +
      ",\"ack_rtt_ms\":" + std::to_string(f->ack_rtt_us / 1000.0) +
      ",\"oldest_frame_ms\":" + std::to_string(f->oldestAge(now_us) / 1000.0) +
      ",\"frames_acked\":" + std::to_string(f->acknowledged) +
      ",\"frames_encoded\":" + std::to_string(f->encoded) +
      ",\"observed_busy_goodput_bps\":" + std::to_string(f->goodput_bps) +
      ",\"max_inflight_frames\":" + std::to_string(f->frameLimit()) +
      ",\"max_inflight_bytes\":" + std::to_string(FlowControl::max_bytes) +
      ",\"max_frame_bytes\":" + std::to_string(FlowControl::max_bytes) +
      ",\"admission_age_ms\":" + std::to_string(f->admissionAgeUs() / 1000.0) +
      ",\"no_ack_timeout_ms\":" + std::to_string(FlowControl::timeout_us / 1000) +
      ",\"max_frame_age_ms\":" + std::to_string(FlowControl::timeout_us / 1000);
}

std::string StreamHub::primaryMetrics(uint64_t now_us) const {
  std::shared_ptr<Subscriber> driver;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    size_t primary = 0;
    for (size_t lane = 0; lane < lanes_.size(); ++lane) {
      if (lanes_[lane]->generation) { primary = lane; break; }
    }
    const uint64_t id = driverIdLocked(primary, now_us);
    for (const auto& sub : subscribers_) {
      if (sub && sub->id == id) { driver = sub; break; }
    }
  }
  return metricsFor(driver, now_us);
}

HubState StreamHub::state() const {
  std::lock_guard<std::mutex> lock(mutex_);
  return state_;
}

ViewerState StreamHub::viewerState(const std::shared_ptr<Subscriber>& sub) const {
  std::lock_guard<std::mutex> lock(mutex_);
  return sub ? sub->state : ViewerState::disconnected;
}

size_t StreamHub::subscriberCount() const {
  std::lock_guard<std::mutex> lock(mutex_);
  return subscribers_.size();
}

CaptureStats StreamHub::stats() const {
  for (const auto& lane : lanes_) {
    if (lane->generation) return lane->capture->stats();
  }
  return lanes_.empty() ? CaptureStats{} : lanes_.front()->capture->stats();
}

std::vector<StreamHub::LaneStats> StreamHub::laneStats() const {
  std::vector<LaneStats> out;
  for (size_t index = 0; index < lanes_.size(); ++index) {
    size_t active = 0;
    for (const auto& sub : subscribers_) {
      if (!sub || sub->failed || sub->lane != index) continue;
      if (videoActive(sub->state)) ++active;
    }
    out.push_back(LaneStats{lanes_[index]->codec, lanes_[index]->capture->stats(), active});
  }
  return out;
}

std::pair<int, int> StreamHub::dimensions() const {
  return lanes_.empty() ? std::pair<int, int>{0, 0} : lanes_.front()->capture->dimensions();
}

std::string StreamHub::error() const {
  for (const auto& lane : lanes_) {
    if (!lane->capture->error().empty()) return lane->capture->error();
  }
  return {};
}

std::string StreamHub::profileLevelId() const { return stats().profile_level_id; }

void StreamHub::setAudioPolicy(AudioPolicy policy) {
  std::lock_guard<std::mutex> lock(mutex_);
  audio_policy_ = policy;
  bumpAudioRevisionLocked();
}

bool StreamHub::startAudio(std::unique_ptr<AudioBackend> backend, std::string& error) {
  if (!backend) {
    error = "no audio backend";
    return false;
  }
  if (!audio_pipeline_.available()) {
    error = "audio is disabled in this build";
    return false;
  }
  const AudioCapabilities caps = backend->capabilities();
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (audio_backend_) {
      error = "audio already started";
      return false;
    }
    audio_backend_ = std::move(backend);
    audio_caps_ = caps;
    if (caps.output) audio_state_ = HubState::idle;
    if (caps.microphone) mic_state_ = MicState::idle;
  }
  if (caps.microphone) startMicWatch();
  {
    std::lock_guard<std::mutex> lock(mutex_);
    bumpAudioRevisionLocked();
  }
  reconcileAudioOutput();
  return true;
}

void StreamHub::startMicWatch() {
  if (audio_backend_->startMicDemand([this](bool demanded) { onMicDemand(demanded); })) return;
  std::lock_guard<std::mutex> lock(mutex_);
  mic_state_ = MicState::unavailable;
}

void StreamHub::clearAudioPendingLocked() {
  for (auto& sub : subscribers_) {
    if (sub) sub->audio_pending.clear();
  }
}

void StreamHub::stopAudio() {
  std::unique_ptr<AudioBackend> backend;
  bool was_streaming = false;
  bool mic_available = false;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    backend = std::move(audio_backend_);
    was_streaming = audio_state_ == HubState::streaming || audio_state_ == HubState::failed;
    mic_available = mic_state_ != MicState::unavailable;
    audio_state_ = HubState::stopped;
    mic_state_ = MicState::unavailable;
    clearAudioPendingLocked();
    bumpAudioRevisionLocked();
  }
  if (backend) {
    if (was_streaming) backend->stopOutput();
    if (mic_available) backend->stopMicDemand();
  }
  {
    std::lock_guard<std::mutex> lock(mic_mutex_);
    audio_pipeline_.resetMic();
  }
  audio_pipeline_.resetOutput();
}

void StreamHub::refreshAudioCapabilities() {
  if (!audio_backend_) return;
  const AudioCapabilities caps = audio_backend_->capabilities();
  bool start_mic = false;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (audio_caps_.output == caps.output && audio_caps_.microphone == caps.microphone &&
        audio_caps_.mic_demand == caps.mic_demand && audio_caps_.loopback_mix == caps.loopback_mix) {
      return;
    }
    audio_caps_ = caps;
    if (audio_state_ == HubState::stopped && caps.output) audio_state_ = HubState::idle;
    if (mic_state_ == MicState::unavailable && caps.microphone) {
      mic_state_ = MicState::idle;
      start_mic = true;
    }
    bumpAudioRevisionLocked();
  }
  if (start_mic) startMicWatch();
  reconcileAudioOutput();
  if (wake_) wake_();
}

void StreamHub::setInputOwner(uint64_t subscriber_id) {
  bool reset = false;
  bool flush = false;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (subscriber_id == input_owner_id_) return;
    input_owner_id_ = subscriber_id;
    if (mic_state_ == MicState::live) mic_state_ = MicState::demanded;
    bumpAudioRevisionLocked();
    if (mic_state_ != MicState::unavailable) {
      reset = true;
      flush = audio_backend_ != nullptr;
    }
  }
  if (reset) {
    std::lock_guard<std::mutex> lock(mic_mutex_);
    audio_pipeline_.resetMic();
  }
  if (flush && audio_backend_) audio_backend_->flushMic();
  if (wake_) wake_();
}

MicResult StreamHub::writeMic(const std::shared_ptr<Subscriber>& sub, AudioFormat format, const uint8_t* data,
                              size_t size) {
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (!sub || sub->state == ViewerState::disconnected) return MicResult::dropped;
    if (sub->id != input_owner_id_) return MicResult::dropped;
    if (mic_state_ == MicState::unavailable) return MicResult::dropped;
    if (!audio_caps_.microphone) return MicResult::dropped;
    if (format == AudioFormat::none) return MicResult::dropped;
  }
  std::vector<int16_t> samples;
  {
    std::lock_guard<std::mutex> lock(mic_mutex_);
    if (!audio_pipeline_.decodeMic(format, data, size, samples)) return MicResult::invalid;
  }
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (mic_state_ == MicState::demanded && sub->id == input_owner_id_) mic_state_ = MicState::live;
  }
  if (!samples.empty() && audio_backend_) audio_backend_->writeMicPcm(samples.data(), samples.size());
  return MicResult::accepted;
}

void StreamHub::setAudioTrack(const std::shared_ptr<Subscriber>& sub, bool enabled) {
  if (!sub) return;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (sub->audio_format == AudioFormat::none || sub->state == ViewerState::disconnected) return;
    sub->audio = enabled ? sub->audio_format : AudioFormat::none;
    if (!enabled) sub->audio_pending.clear();
  }
  reconcileAudioOutput();
}

void StreamHub::reconcileAudioOutput() {
  enum class Action : uint8_t { none, start, stop };
  Action action = Action::none;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    const bool wanted = std::any_of(subscribers_.begin(), subscribers_.end(),
        [](const std::shared_ptr<Subscriber>& sub) { return sub && sub->audio != AudioFormat::none; });
    if (audio_state_ == HubState::idle && wanted && audio_caps_.output) {
      audio_state_ = HubState::streaming;
      action = Action::start;
    } else if (audio_state_ == HubState::streaming && !wanted) {
      audio_state_ = HubState::idle;
      action = Action::stop;
    }
  }
  if (action == Action::none || !audio_backend_) return;
  if (action == Action::stop) {
    audio_backend_->stopOutput();
    audio_pipeline_.resetOutput();
    return;
  }
  if (audio_backend_->startOutput(
          [this](const int16_t* pcm, size_t frames, uint64_t capture_us) { onAudio(pcm, frames, capture_us); },
          [this](const std::string& message) { onAudioError(message); })) return;
  std::lock_guard<std::mutex> lock(mutex_);
  if (audio_state_ != HubState::failed) failAudioLocked("audio output failed to start");
}

void StreamHub::onAudio(const int16_t* interleaved_stereo, size_t frames, uint64_t capture_us) {
  AudioDemand demand;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (audio_state_ != HubState::streaming) return;
    for (const auto& sub : subscribers_) {
      if (!sub) continue;
      if (sub->audio == AudioFormat::opus) demand.opus = true;
      else if (sub->audio == AudioFormat::pcm) demand.pcm = true;
    }
  }

  std::vector<std::shared_ptr<const AudioFrame>> emitted =
      audio_pipeline_.feed(interleaved_stereo, frames, capture_us, demand);
  if (emitted.empty()) return;

  using AudioRtcDelivery = std::tuple<std::function<void(uint32_t, const AudioPacket&)>, uint32_t, AudioPacket>;
  std::vector<AudioRtcDelivery> rtc_deliveries;
  bool wake = false;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (audio_state_ != HubState::streaming) return;
    for (const auto& frame : emitted) {
      for (auto& sub : subscribers_) {
        if (!sub || sub->audio == AudioFormat::none || sub->failed) continue;
        if (sub->state == ViewerState::disconnected) continue;
        if (sub->audio == AudioFormat::opus && frame->opus.empty()) continue;
        if (sub->audio == AudioFormat::pcm && frame->pcm.empty()) continue;
        const AudioPacket packet{nextNonZero(sub->audio_sequence), frame};
        if (sub->sinks.audio) {
          rtc_deliveries.emplace_back(sub->sinks.audio, sub->generation, packet);
        } else {
          const bool was_empty = sub->audio_pending.empty();
          sub->audio_pending.push_back(packet);
          if (sub->audio_pending.size() > max_audio_pending) sub->audio_pending.pop_front();
          if (was_empty) wake = true;
        }
      }
    }
  }
  for (const auto& [sink, generation, packet] : rtc_deliveries) sink(generation, packet);
  if (wake && wake_) wake_();
}

void StreamHub::failAudioLocked(std::string_view message) {
  audio_state_ = HubState::failed;
  audio_error_ = message;
  clearAudioPendingLocked();
  bumpAudioRevisionLocked();
}

void StreamHub::onAudioError(const std::string& message) {
  bool changed = false;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (audio_state_ == HubState::idle || audio_state_ == HubState::streaming) {
      failAudioLocked(message);
      changed = true;
    }
  }
  if (changed && wake_) wake_();
}

void StreamHub::onMicDemand(bool demanded) {
  bool reset = false;
  bool changed = false;
  {
    std::lock_guard<std::mutex> lock(mutex_);
    if (mic_state_ == MicState::unavailable) return;
    if (demanded && mic_state_ == MicState::idle) {
      mic_state_ = MicState::demanded;
      bumpAudioRevisionLocked();
      changed = true;
    } else if (!demanded && (mic_state_ == MicState::demanded || mic_state_ == MicState::live)) {
      mic_state_ = MicState::idle;
      bumpAudioRevisionLocked();
      reset = true;
      changed = true;
    }
  }
  if (reset) {
    std::lock_guard<std::mutex> lock(mic_mutex_);
    audio_pipeline_.resetMic();
  }
  if (changed && wake_) wake_();
}

bool StreamHub::popAudio(const std::shared_ptr<Subscriber>& sub, uint64_t now_us, AudioPacket& packet,
                         bool& more_pending) {
  more_pending = false;
  std::lock_guard<std::mutex> lock(mutex_);
  if (!sub || sub->state == ViewerState::disconnected) return false;
  while (!sub->audio_pending.empty() && audioStale(sub->audio_pending.front().frame->capture_us, now_us)) {
    sub->audio_pending.pop_front();
  }
  if (sub->audio_pending.empty()) return false;
  packet = std::move(sub->audio_pending.front());
  sub->audio_pending.pop_front();
  more_pending = !sub->audio_pending.empty();
  return true;
}

AudioStatus StreamHub::audioStatus(const std::shared_ptr<Subscriber>& sub) const {
  std::lock_guard<std::mutex> lock(mutex_);
  const AudioCapabilities caps = liveCapabilitiesLocked();
  uint8_t flags = 0;
  if (caps.output) flags |= audio_state_output;
  if (sub && sub->role != SubscriberRole::watch && caps.microphone) flags |= audio_state_mic;
  if (sub && (mic_state_ == MicState::demanded || mic_state_ == MicState::live) &&
      sub->id == input_owner_id_ && caps.microphone) {
    flags |= audio_state_mic_demand;
  }
  if (caps.loopback_mix) flags |= audio_state_loopback_mix;
  if (audio_policy_.background_continue) flags |= audio_state_bg_continue;
  if (audio_policy_.echo_cancellation) flags |= audio_state_aec;
  if (audio_policy_.noise_suppression) flags |= audio_state_ns;
  if (audio_policy_.auto_gain_control) flags |= audio_state_agc;
  return {flags, audio_revision_};
}

HubState StreamHub::audioState() const {
  std::lock_guard<std::mutex> lock(mutex_);
  return audio_state_;
}

MicState StreamHub::micState() const {
  std::lock_guard<std::mutex> lock(mutex_);
  return mic_state_;
}

AudioCapabilities StreamHub::audioCapabilities() const {
  std::lock_guard<std::mutex> lock(mutex_);
  return liveCapabilitiesLocked();
}

AudioCapabilities StreamHub::liveCapabilitiesLocked() const {
  AudioCapabilities caps = audio_caps_;
  caps.output = (audio_state_ == HubState::idle || audio_state_ == HubState::streaming) && audio_caps_.output;
  caps.microphone = mic_state_ != MicState::unavailable && audio_caps_.microphone;
  caps.mic_demand = caps.microphone && audio_caps_.mic_demand;
  caps.loopback_mix = audio_backend_ != nullptr && audio_caps_.loopback_mix;
  return caps;
}

AudioPolicy StreamHub::audioPolicy() const {
  std::lock_guard<std::mutex> lock(mutex_);
  return audio_policy_;
}

std::string StreamHub::audioError() const {
  std::lock_guard<std::mutex> lock(mutex_);
  return audio_error_;
}

void StreamHub::bumpAudioRevisionLocked() {
  nextNonZero(audio_revision_);
}

}  // namespace relay
