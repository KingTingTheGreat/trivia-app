// this ws logic is only needed on the play/buzzer page

function handleWSCloseAndError() {
  document.getElementById("player-data").innerHTML =
    `<div class="m-8">${loading}</div>`;
  new Promise((resolve) => setTimeout(resolve, 500)).then(() => {
    // console.log("reloading page after ws close/error");
    // const name = window.location.pathname.split("/").pop();
    // fetch(`/player?name=${name}`).then((res) => {
    //   if (res.status === 200) {
    //     window.location.reload();
    //   } else {
    window.location.href = "/";
    // }
    // });
  });
}

if (window.location.pathname.startsWith("/play")) {
  // htmx reconnects (with backoff) after these close codes: abnormal closure
  // (dropped connection, phone asleep), service restart, try again later.
  // a reconnect re-verifies the player (see wsOpen below) and the server
  // sends the current screen. give up after a few failures in a row, e.g.
  // if the player no longer exists.
  const RECONNECT_CODES = [1006, 1012, 1013];
  const MAX_RECONNECTS = 5;
  let failedReconnects = 0;

  document.addEventListener("htmx:wsClose", (e) => {
    console.log("ws close event", e.detail.event.code);
    if (
      RECONNECT_CODES.includes(e.detail.event.code) &&
      failedReconnects < MAX_RECONNECTS
    ) {
      failedReconnects++;
      document.getElementById("player-data").innerHTML =
        `<div class="m-8">${loading}</div>`;
      return;
    }
    handleWSCloseAndError();
  });

  // document.addEventListener("htmx:wsError", () => {
  //   console.log("ws error event");
  //   handleWSCloseAndError();
  // });

  document.addEventListener("htmx:wsOpen", (e) => {
    failedReconnects = 0;
    e.detail.event.currentTarget.send(
      JSON.stringify({
        name: "",
        HEADERS: { "HX-Current-URL": window.location.href },
      }),
    );
  });

  document.addEventListener("htmx:wsBeforeMessage", () => {
    console.log("buzzing in");
  });

  document.addEventListener("htmx:wsAfterMessage", (e) => {
    console.log("new buzzer", e.detail.message);
  });
}
