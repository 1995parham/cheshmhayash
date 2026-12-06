import { describe, expect, it, vi } from "vitest";
import {
  ApiError,
  aggregateOverview,
  dispatch,
  readBody,
  splitFrames,
  type TapHandlers,
} from "./api";
import type { JszData, JszStream } from "./types";

type Reply = { server: { name: string }; data: JszData };

// stream builds one server's report of the stream ORDERS in account APP.
function stream(leader: string, messages: number, consumers: JszStream["consumer_detail"]) {
  return {
    name: "ORDERS",
    cluster: { leader },
    state: { messages, bytes: messages * 10 },
    consumer_detail: consumers,
  };
}

function reply(server: string, s: JszStream): Reply {
  return {
    server: { name: server },
    data: {
      meta_cluster: { name: "east", leader: "n1" },
      account_details: [{ name: "APP", stream_detail: [s] }],
    },
  };
}

describe("aggregateOverview", () => {
  it("counts each stream and consumer once, from its own leader", () => {
    // n1 leads the stream, n2 leads the consumer; n3 is a stale follower
    // listed first, so first-seen must not win over the leader.
    const replies = [
      reply("n3", stream("n1", 1, [{ name: "c1", cluster: { leader: "n2" }, num_pending: 1 }])),
      reply("n1", stream("n1", 100, [{ name: "c1", cluster: { leader: "n2" }, num_pending: 5 }])),
      reply("n2", stream("n1", 50, [{ name: "c1", cluster: { leader: "n2" }, num_pending: 42 }])),
    ];

    const agg = aggregateOverview(replies);

    expect(agg.cluster).toBe("east");
    expect(agg.totalAccounts).toBe(1);
    expect(agg.totalStreams).toBe(1);
    expect(agg.totalConsumers).toBe(1);
    const s = agg.accountList[0]?.streams[0];
    expect(s?.state?.messages).toBe(100); // stream leader n1
    expect(s?.consumers).toHaveLength(1);
    expect(s?.consumers[0]?.num_pending).toBe(42); // consumer leader n2
    expect(agg.totalMessages).toBe(100);
    expect(agg.totalBytes).toBe(1000);
  });

  it("keeps the first report when no server claims leadership", () => {
    const replies = [
      reply("n1", stream("", 7, [{ name: "c1", num_pending: 3 }])),
      reply("n2", stream("", 9, [{ name: "c1", num_pending: 4 }])),
    ];
    const s = aggregateOverview(replies).accountList[0]?.streams[0];
    expect(s?.state?.messages).toBe(7);
    expect(s?.consumers[0]?.num_pending).toBe(3);
  });

  it("sorts accounts by stream count and tolerates empty replies", () => {
    const replies: Reply[] = [
      { server: { name: "n1" }, data: {} },
      {
        server: { name: "n2" },
        data: {
          account_details: [
            { name: "ONE", stream_detail: [{ name: "a" }] },
            { name: "TWO", stream_detail: [{ name: "b" }, { name: "c" }] },
          ],
        },
      },
    ];
    const agg = aggregateOverview(replies);
    expect(agg.accountList.map((a) => a.name)).toEqual(["TWO", "ONE"]);
    expect(agg.totalStreams).toBe(3);
    expect(aggregateOverview([]).totalAccounts).toBe(0);
  });
});

describe("readBody", () => {
  it("parses a JSON error body", async () => {
    const r = new Response(JSON.stringify({ message: "no such stream" }), { status: 404 });
    expect(await readBody(r)).toEqual({ message: "no such stream" });
  });

  it("returns a plain-text error body as text", async () => {
    const r = new Response("upstream timed out\n", { status: 502 });
    expect(await readBody(r)).toBe("upstream timed out\n");
  });

  it("feeds ApiError a readable message either way", async () => {
    const json = new ApiError(404, await readBody(new Response('{"message":"gone"}')));
    // net/http's http.Error ends the text with a newline
    const text = new ApiError(502, await readBody(new Response("bad gateway\n")));
    const empty = new ApiError(500, await readBody(new Response("")));
    expect(json.message).toBe("gone");
    expect(text.message).toBe("bad gateway");
    expect(empty.message).toBe("HTTP 500");
  });
});

describe("tap SSE parsing", () => {
  function handlers() {
    return {
      onMessage: vi.fn<TapHandlers["onMessage"]>(),
      onStats: vi.fn<TapHandlers["onStats"]>(),
      onEnd: vi.fn<TapHandlers["onEnd"]>(),
    };
  }

  it("splits complete frames and keeps the rest", () => {
    expect(splitFrames('data: {"a":1}\n\nevent: stats\ndata: {}\n\nda')).toEqual({
      frames: ['data: {"a":1}', "event: stats\ndata: {}"],
      rest: "da",
    });
    expect(splitFrames("partial")).toEqual({ frames: [], rest: "partial" });
  });

  it("dispatches by event name, with message as the default", () => {
    const h = handlers();
    dispatch('data: {"subject":"a.b"}', h);
    dispatch('event: stats\ndata: {"messages":3}', h);
    dispatch('event: end\ndata: {"reason":"max duration"}', h);
    dispatch("event: end\ndata: {}", h);
    expect(h.onMessage).toHaveBeenCalledWith({ subject: "a.b" });
    expect(h.onStats).toHaveBeenCalledWith({ messages: 3 });
    expect(h.onEnd).toHaveBeenNthCalledWith(1, "max duration");
    expect(h.onEnd).toHaveBeenNthCalledWith(2, "end");
  });

  it("joins multi-line data and ignores heartbeats and unknown events", () => {
    const h = handlers();
    dispatch('data: {"subject":\ndata: "x"}', h);
    dispatch(": heartbeat", h);
    dispatch("event: other\ndata: {}", h);
    expect(h.onMessage).toHaveBeenCalledTimes(1);
    expect(h.onMessage).toHaveBeenCalledWith({ subject: "x" });
    expect(h.onStats).not.toHaveBeenCalled();
    expect(h.onEnd).not.toHaveBeenCalled();
  });
});
