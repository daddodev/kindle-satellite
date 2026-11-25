// window.kindle: the Kindle's state and controls for the page the renderer
// shows. Listen for "state" to redraw when the battery, the front light or
// the sleep state change.
(() => {
    if (window.kindle) return
    const events = new EventTarget()
    let state = null
    const send = (command) => window.__kindleCommand(command)
    window.kindle = {
        get state() {
            return state
        },
        setLight: (percent) => send({ type: "light", light: Math.round(percent) }),
        sleep: () => send({ type: "sleep" }),
        addEventListener: (type, fn, options) => events.addEventListener(type, fn, options),
        removeEventListener: (type, fn, options) => events.removeEventListener(type, fn, options),
    }
    Object.defineProperty(window, "__kindleState", {
        value: (next) => {
            state = next
            document.documentElement.classList.toggle("kindle-asleep", next.asleep)
            events.dispatchEvent(new CustomEvent("state", { detail: next }))
        },
    })
})()
