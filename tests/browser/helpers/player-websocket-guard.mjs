const PRESENTATION_UPLINK_PATH = '/fallout.terminal.player.v1.PlayerService/PresentationUplink';

// The standard ConnectRPC transport opens a WebSocket only for the
// client-streaming presentation uplink. Any other WebSocket is a legacy
// player transport: it throws and counts in window[counter]. The uplink's
// requested subprotocols, which name its codec, collect in
// window.__presentationUplinkProtocols.
export async function allowOnlyPresentationUplinkWebSocket(target, counter) {
  await target.addInitScript(({ counterName, uplinkPath }) => {
    window[counterName] = 0;
    window.__presentationUplinkProtocols = [];
    const NativeWebSocket = window.WebSocket;
    window.WebSocket = class PresentationUplinkOnlyWebSocket extends NativeWebSocket {
      constructor(url, protocols) {
        if (new URL(String(url), window.location.href).pathname !== uplinkPath) {
          window[counterName] += 1;
          throw new Error('the player may open a WebSocket only for the presentation uplink');
        }
        super(url, protocols);
        window.__presentationUplinkProtocols.push(...[protocols ?? []].flat());
      }
    };
  }, { counterName: counter, uplinkPath: PRESENTATION_UPLINK_PATH });
}
