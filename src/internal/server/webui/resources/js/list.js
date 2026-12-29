"use strict"

function fileName(row) {
    // The optional trailing slash is part of the label, not the directory name.
    const label = $("a", row).textContent
    return label.endsWith("/") ? label.slice(0, -1) : label
}

class FileList {
    constructor(table) {
        this.table = table
        for (const header of table.tHead.rows[0].cells) {
            const button = document.createElement("button")
            button.textContent = header.textContent
            button.addEventListener("click", () => this.sort(header.cellIndex))
            header.replaceChildren(button)
        }
        this.initialize()
    }

    initialize() {
        const body = this.table.tBodies[0]
        const empty = body.rows[0].classList.contains("empty")
        for (const header of this.table.tHead.rows[0].cells) {
            $("button", header).disabled = empty
            if (empty) header.removeAttribute("aria-sort")
        }
        if (empty) {
            this.column = undefined
            this.direction = undefined
            return
        }

        const pad = n => String(n).padStart(2, "0")
        for (const row of body.rows) {
            row.title = fileName(row)
            const cell = row.cells[2]
            const d = new Date(cell.title)
            cell.textContent = `${d.getFullYear()}-${pad(d.getMonth()+1)}-${pad(d.getDate())} ` +
                `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
        }
        this.sort(0, 1)
    }

    sort(column, direction = this.column === column ? -this.direction : 1) {
        this.column = column
        this.direction = direction
        const body = this.table.tBodies[0]
        const entries = Array.from(body.rows, row => ({
            row,
            directory: row.classList.contains("dirItem"),
            name: fileName(row),
            key: column === 2 ? Date.parse(row.cells[2].title)
                : column === 1 ? parseInt(row.cells[1].title, 10) : 0,
        }))
        entries.sort((a, b) => {
            // Only time sorting interleaves files and directories.
            const directoriesFirst = b.directory - a.directory
            if (column !== 2 && directoriesFirst) return directoriesFirst
            return (a.key - b.key) * direction || directoriesFirst ||
                a.name.localeCompare(b.name) * (column === 0 ? direction : 1)
        })
        const sorted = document.createDocumentFragment()
        for (const entry of entries) sorted.append(entry.row)
        body.append(sorted)
        for (const header of this.table.tHead.rows[0].cells) {
            if (header.cellIndex === column)
                header.setAttribute("aria-sort", direction === 1 ? "ascending" : "descending")
            else header.removeAttribute("aria-sort")
        }
    }
}

// Navigation and file operations share one directory. A newer navigation can
// supersede a pending one, but writes own the page through their final refresh.
class DirectoryPage {
    #request
    #locked = false

    constructor(main, list) {
        this.main = main
        this.readOnly = document.body.hasAttribute("data-readonly")
        this.list = list
        this.directory = new URL(".", location.href)
        if (HTMLElement.prototype.showPopover) this.menu = new FileMenu(this)
        main.addEventListener("click", event => {
            const link = event.target.closest("a")
            if (!link || event.defaultPrevented || event.button !== 0 || event.ctrlKey ||
                event.metaKey || event.shiftKey || event.altKey || link.target ||
                link.hasAttribute("download") || link.origin !== location.origin ||
                !link.pathname.endsWith("/")) return
            event.preventDefault()
            if (!this.main.inert) this.#load(link.href, true)
        })
        window.addEventListener("popstate", () => {
            // History can change even with a modal open. Reconcile it on unlock.
            if (!this.#locked) this.#load(location.href, false)
        })
    }

    get busy() {
        return this.#locked || !!this.#request
    }

    async runAction(action) {
        if (this.busy) return
        this.#locked = true
        this.main.inert = true
        const initialURL = location.href
        try {
            // Invoke synchronously to preserve user activation for the picker.
            let changed = false
            try {
                changed = await action(this.directory)
            } catch (error) {
                await errorDialog(error.message)
            }
            if (changed || location.href !== initialURL) await this.#refresh()
        } finally {
            this.main.inert = false
            this.#locked = false
        }
    }

    async #refresh() {
        let url
        do {
            url = location.href
            await this.#load(url, false)
        } while (url !== location.href)
    }

    async #load(url, push) {
        this.menu?.hide()
        this.#request?.abort()
        const request = this.#request = new AbortController()
        // On popstate the URL has already changed. Until the new listing arrives,
        // relative links in the old one would resolve against the wrong directory.
        if (!push) this.main.inert = true
        const toolbar = $(".toolbar", this.main)
        if (toolbar) toolbar.inert = true
        try {
            const response = await fetch(url, { signal: request.signal })
            if (response.status !== 200 || response.redirected) throw new Error("Navigation failed")
            const page = new DOMParser().parseFromString(await response.text(), "text/html")
            if (request.signal.aborted) return
            const path = $(".path", page)
            const body = $("#files tbody", page)
            if (!path || !body || page.body.dataset.cacheid !== document.body.dataset.cacheid ||
                page.body.hasAttribute("data-readonly") !== this.readOnly)
                throw new Error("Page changed")

            if (push) history.pushState(null, "", url)
            this.directory = new URL(".", url)
            document.title = page.title
            $(".path", this.main).replaceWith(path)
            I18nTree(body)
            this.list.table.tBodies[0].replaceWith(body)
            this.list.initialize()
        } catch {
            if (!request.signal.aborted && (push || location.href === url)) location.assign(url)
        } finally {
            if (this.#request === request) {
                this.#request = null
                this.main.inert = this.#locked
                if (toolbar) toolbar.inert = false
            }
        }
    }
}

function childURL(directory, name, folder = false) {
    if (!name || name === "." || name === ".." || name.includes("/"))
        throw new Error(I18nText("Invalid name"))
    return new URL(encodeURIComponent(name) + (folder ? "/" : ""), directory)
}

function request(method, url, body, headers, onProgress) {
    return new Promise((resolve, reject) => {
        const xhr = new XMLHttpRequest()
        xhr.open(method, url)
        for (const [key, value] of Object.entries(headers)) xhr.setRequestHeader(key, value)
        if (onProgress) xhr.upload.onprogress = event => onProgress(event.loaded)
        xhr.onloadend = () => {
            if (xhr.status >= 200 && xhr.status < 300) resolve()
            else {
                const error = new Error(xhr.status || I18nText("Connection failed"))
                error.status = xhr.status
                reject(error)
            }
        }
        xhr.send(body)
    })
}

const webdav = {
    mkdir(url) {
        return request("MKCOL", url, null, {})
    },
    remove(url) {
        return request("DELETE", url, null, {})
    },
    copy(source, destination, overwrite) {
        return request("COPY", source, null, {
            Destination: destination.pathname,
            Overwrite: overwrite ? "T" : "F",
        })
    },
    put(url, chunk, overwrite, progress) {
        return request("PUT", url, chunk, overwrite ? {} : { "If-None-Match": "*" }, progress)
    },
    patch(url, chunk, offset, progress) {
        return request("PATCH", url, chunk, {
            "Content-Type": "application/x-sabredav-partialupdate",
            "X-Update-Range": `bytes=${offset}-`,
        }, progress)
    },
}

const maxUploadRetries = 3
const transientStatus = new Set([0, 408, 429, 502, 503, 504])

function retryDelay(attempt) {
    return new Promise(resolve => setTimeout(resolve, 500 * 2 ** attempt))
}

async function putFirstChunk(url, chunk, overwrite, progress) {
    let previousError
    for (let attempt = 0; ; attempt++) {
        progress(0)
        try {
            return await webdav.put(url, chunk, overwrite, progress)
        } catch (error) {
            // A previous PUT may have created a partial file. Never apply a
            // remembered conflict choice to an uncertain write.
            if (previousError && error.status === 412) throw previousError
            if (!transientStatus.has(error.status) || attempt === maxUploadRetries) throw error
            previousError = error
            await retryDelay(attempt)
        }
    }
}

async function patchChunk(url, chunk, offset, progress) {
    for (let attempt = 0; ; attempt++) {
        try {
            return await webdav.patch(url, chunk, offset, progress)
        } catch (error) {
            // A fixed offset lets us replay even a partially written chunk.
            if (attempt === maxUploadRetries ||
                (error.status !== 500 && !transientStatus.has(error.status))) throw error
            progress(0)
            await retryDelay(attempt)
        }
    }
}

async function uploadFile(file, directory, conflicts, onProgress) {
    // Keep the first PUT below Go's HTTP/1.1 unread-body limit (256 KiB).
    // Otherwise an early 412 can close the connection mid-upload and Firefox
    // reports a network error instead of exposing the conflict to XHR.
    const first = file.slice(0, 128 * 1024)
    const chunkSize = 64 * 1024 * 1024
    let name = file.name
    const url = await conflicts.write(directory, file.name, false, (target, overwrite, candidate) => {
        name = candidate
        return putFirstChunk(target, first, overwrite, loaded => onProgress(name, loaded))
    })
    if (!url) return
    for (let offset = first.size; offset < file.size; offset += chunkSize) {
        const chunk = file.slice(offset, offset + chunkSize)
        const progress = loaded => onProgress(name, offset + loaded)
        await patchChunk(url, chunk, offset, progress)
    }
}

function formatSeconds(seconds) {
    if (seconds > 86400) return I18nText("More than 1 day")
    const parts = []
    let left = Math.max(1, Math.round(seconds))
    while (left >= 60) {
        parts.unshift(String(left % 60).padStart(2, "0"))
        left = Math.floor(left / 60)
    }
    return [left, ...parts].join(":")
}

class TransferProgress {
    #time = performance.now()
    #value = 0
    #speed = 0

    eta(value, total) {
        const now = performance.now()
        const elapsed = now - this.#time
        const delta = value - this.#value
        if (delta < 0) this.#speed = 0
        if (elapsed > 0 && delta > 0) {
            // Exponential smoothing with a one-second half-life.
            const weight = this.#speed ? 0.5 ** (elapsed / 1000) : 0
            this.#speed = this.#speed * weight + delta / elapsed * (1 - weight)
        }
        this.#time = now
        this.#value = value
        return this.#speed && value < total
            ? formatSeconds((total - value) / this.#speed / 1000) : ""
    }
}

async function withProgress(title, icon, failure, action) {
    const dialog = new ProgressDialog(I18nText(title), icon)
    const closed = dialog.open()
    let currentName
    const update = (name, fraction, eta) => {
        currentName = name
        dialog.update(name, fraction, eta)
    }
    const report = error => {
        const message = `${I18nText(failure)} (${error.message})`
        dialog.error(currentName ? `${message}: ${currentName}` : message)
    }
    try {
        await action(update, report)
    } catch (error) {
        report(error)
    } finally {
        dialog.finish()
        await closed
    }
    // Even a failed batch may have changed the directory.
    return true
}

async function newFolder(directory) {
    const name = await inputDialog(I18nText("New folder"), "newFolderIcon",
        I18nText("New folder name:"), "new folder")
    if (name === null) return false
    return withProgress("Creating", "newFolderIcon", "Create folder failed", async update => {
        update(name)
        await webdav.mkdir(childURL(directory, name, true))
    })
}

function selectFiles() {
    return new Promise(resolve => {
        const input = document.createElement("input")
        input.type = "file"
        input.multiple = true
        input.onchange = () => resolve(Array.from(input.files))
        input.oncancel = () => resolve([])
        input.click()
    })
}

async function upload(directory, files) {
    if (!files) files = await selectFiles()
    if (!files.length) return false
    return withProgress("Uploading", "uploadFileIcon", "Upload failed", async (update, report) => {
        const total = files.reduce((sum, file) => sum + file.size, 0)
        const conflicts = new ConflictPolicy()
        const progress = new TransferProgress()
        let completed = 0
        for (const file of files) {
            const onProgress = (name, loaded) => {
                const value = completed + loaded
                update(name, total ? value / total : 0, progress.eta(value, total))
            }
            try {
                onProgress(file.name, 0)
                await uploadFile(file, directory, conflicts, onProgress)
                completed += file.size
            } catch (error) {
                report(error)
            }
        }
    })
}

function siblingName(name, folder, suffix) {
    const dot = folder ? -1 : name.indexOf(".")
    const split = dot > 0 ? dot : name.length
    let stem = name.slice(0, split)
    if (suffix === undefined) {
        const match = /\(([0-9]+)\)$/.exec(stem)
        suffix = match ? BigInt(match[1]) + 1n : 1
        if (match) stem = stem.slice(0, match.index)
    }
    return `${stem}(${suffix})${name.slice(split)}`
}

async function askConflict(name) {
    const dialog = new Dialog(I18nText("Name conflict"), "errorIcon",
        `<p><span data-t>Already exists</span>:<bdi class="dialogName"></bdi></p>
         <label class="row conflictChoice"><input type="checkbox"><span data-t>Always do this for this batch</span></label>`,
        iconButton("Skip", "skipIcon", { value: "skip", autofocus: true }),
        iconButton("Rename", "renameIcon", { value: "rename" }),
        iconButton("Overwrite", "overwriteIcon", { value: "overwrite" }))
    $(".dialogName", dialog.element).textContent = name
    const choice = await dialog.open()
    return { choice: choice || "skip", remember: !!choice && $("input", dialog.element).checked }
}

// One policy per batch. Even a remembered overwrite starts with a protected write.
class ConflictPolicy {
    #choice

    async write(directory, name, folder, send) {
        let choice = this.#choice
        let candidate = name
        for (;;) {
            const url = childURL(directory, candidate)
            try {
                await send(url, false, candidate)
                return url
            } catch (error) {
                if (error.status !== 412) throw error
            }

            if (!choice) {
                const decision = await askConflict(name)
                choice = decision.choice
                if (decision.remember) this.#choice = choice
            }
            if (choice === "skip") return null
            if (choice === "overwrite") {
                await send(url, true, candidate)
                return url
            }
            candidate = siblingName(candidate, folder)
        }
    }
}

async function copyEntry(directory, entry) {
    const name = siblingName(entry.name, entry.folder, "copy")
    return withProgress("Copying", "copyIcon", "Copy failed", async update => {
        await new ConflictPolicy().write(directory, name, entry.folder, (url, overwrite, candidate) => {
            update(candidate)
            return webdav.copy(entry.url, url, overwrite)
        })
    })
}

async function deleteEntry(entry) {
    const prompt = entry.folder ? "Delete this folder and all its contents?" : "Delete this file?"
    const dialog = new Dialog(I18nText("Delete"), "deleteIcon",
        `<p><span data-t>${prompt}</span><bdi class="dialogName"></bdi></p>`,
        iconButton("Cancel", "closeIcon", { value: "cancel", autofocus: true }),
        iconButton("Confirm", "confirmIcon", { value: "delete" }))
    $(".dialogName", dialog.element).textContent = entry.name
    if (await dialog.open() !== "delete") return false
    return withProgress("Deleting", "deleteIcon", "Delete failed", async update => {
        update(entry.name)
        await webdav.remove(entry.url)
    })
}

class FileMenu {
    #entry
    #hold
    #longPressed = false

    constructor(page) {
        this.page = page
        const menu = this.element = document.createElement("div")
        // Firefox can fire contextmenu on button-down. Automatic dismissal would
        // close the menu if that same button is released just outside its edge.
        menu.popover = "manual"
        menu.className = "fileMenu"
        this.download = iconButton("Download", "downloadIcon", { download: true })
        menu.append(this.download)
        if (!page.readOnly) {
            menu.append(
                iconButton("Copy", "copyIcon", { value: "copy" }),
                iconButton("Delete", "deleteIcon", { value: "delete" }),
            )
        }
        page.main.append(menu)
        menu.addEventListener("beforetoggle", event => {
            if (event.newState === "closed") {
                this.#entry.row.classList.remove("menuTarget")
                this.#entry = null
            }
        })
        menu.addEventListener("click", event => this.#activate(event))
        menu.addEventListener("keydown", event => this.#navigate(event))
        const hideOutside = event => {
            if (!menu.contains(event.target)) this.hide()
        }
        document.addEventListener("pointerdown", hideOutside, true)
        document.addEventListener("focusin", hideOutside)
        for (const type of ["blur", "resize", "scroll"])
            window.addEventListener(type, () => this.hide())

        const table = page.list.table
        table.addEventListener("contextmenu", event => {
            // Some browsers dispatch contextmenu before the hold timer fires.
            const holding = !!this.#hold
            this.#cancelHold()
            const row = this.#target(event)
            if (!row) return
            event.preventDefault()
            if (this.#entry?.row === row && this.#longPressed) return
            if (holding) this.#longPressed = true
            const rect = row.getBoundingClientRect()
            this.show(row, event.clientX || rect.left, event.clientY || rect.bottom)
        })
        this.#bindTouch(table)
    }

    #target(event) {
        if (this.page.busy || event.defaultPrevented || !window.getSelection().isCollapsed) return
        const row = event.target.closest("tbody tr:not(.empty)")
        if (row && !(this.page.readOnly && row.classList.contains("dirItem"))) return row
    }

    #cancelHold() {
        clearTimeout(this.#hold)
        this.#hold = null
    }

    #bindTouch(table) {
        let start
        table.addEventListener("pointerdown", event => {
            if (event.pointerType !== "touch" || !event.isPrimary) return
            this.#longPressed = false
            const row = this.#target(event)
            if (!row) return
            start = { x: event.clientX, y: event.clientY }
            this.#hold = setTimeout(() => {
                this.#hold = null
                if (!row.isConnected || this.#target(event) !== row) return
                this.#longPressed = true
                this.show(row, start.x, start.y)
            }, 450)
        })
        table.addEventListener("pointermove", event => {
            if (this.#hold && Math.hypot(event.clientX - start.x, event.clientY - start.y) > 10)
                this.#cancelHold()
        })
        for (const type of ["pointerup", "pointercancel"])
            table.addEventListener(type, () => this.#cancelHold())
        // Suppress the compatibility mouse events that would follow a long press.
        table.addEventListener("touchend", event => {
            if (this.#longPressed && event.cancelable) event.preventDefault()
            this.#longPressed = false
        }, { passive: false })
    }

    hide() {
        this.#cancelHold()
        if (this.#entry) this.element.hidePopover()
    }

    show(row, x, y) {
        this.hide()
        const menu = this.element
        const link = $("a", row)
        const folder = row.classList.contains("dirItem")
        const url = new URL(link.href)
        // Use the resource path without the navigation-only directory slash.
        if (folder) url.pathname = url.pathname.slice(0, -1)
        this.#entry = { name: fileName(row), folder, url, link, row }
        this.download.hidden = folder
        this.download.href = url.href + "?download"
        menu.showPopover()
        row.classList.add("menuTarget")
        menu.style.left = Math.max(0, Math.min(x, innerWidth - menu.offsetWidth)) + "px"
        menu.style.top = Math.max(0, Math.min(y, innerHeight - menu.offsetHeight)) + "px"
        $(".button:not([hidden])", menu).focus({ preventScroll: true })
    }

    #activate(event) {
        const item = event.target.closest(".button")
        const target = this.#entry
        if (!item || !target) return
        this.hide()
        if (item === this.download) return
        if (item.value === "copy") this.page.runAction(directory => copyEntry(directory, target))
        if (item.value === "delete") this.page.runAction(() => deleteEntry(target))
    }

    #navigate(event) {
        if (event.key === "Escape") {
            event.preventDefault()
            const link = this.#entry.link
            this.hide()
            link.focus({ preventScroll: true })
            return
        }
        if (!["ArrowUp", "ArrowDown"].includes(event.key)) return
        event.preventDefault()
        const items = Array.from($$(".button:not([hidden])", this.element))
        const delta = event.key === "ArrowDown" ? 1 : -1
        items[(items.indexOf(document.activeElement) + delta + items.length) % items.length].focus()
    }
}

function initActions(main, page) {
    const toolbar = document.createElement("div")
    toolbar.className = "row toolbar"
    const uploadButton = iconButton("Upload", "uploadFileIcon")
    const folderButton = iconButton("New folder", "newFolderIcon")
    uploadButton.addEventListener("click", () => page.runAction(upload))
    folderButton.addEventListener("click", () => page.runAction(newFolder))
    toolbar.append(uploadButton, folderButton)
    $(".path", main).after(toolbar)

    const mask = document.createElement("div")
    mask.id = "DropUploadMask"
    mask.innerHTML = "<div>Drop files to upload</div>"
    I18nElement(mask.firstElementChild)
    main.append(mask)
    let depth = 0
    document.addEventListener("dragenter", event => {
        if (!event.dataTransfer.types.includes("Files")) return
        event.preventDefault()
        if (!page.busy && ++depth === 1) mask.classList.add("Show")
    })
    document.addEventListener("dragover", event => {
        if (!event.dataTransfer.types.includes("Files")) return
        event.preventDefault()
        event.dataTransfer.dropEffect = page.busy ? "none" : "copy"
    })
    document.addEventListener("dragleave", event => {
        if (depth && event.dataTransfer.types.includes("Files") && --depth === 0)
            mask.classList.remove("Show")
    })
    document.addEventListener("drop", event => {
        if (!event.dataTransfer.types.includes("Files")) return
        event.preventDefault()
        depth = 0
        mask.classList.remove("Show")
        const files = Array.from(event.dataTransfer.files)
        page.runAction(directory => upload(directory, files))
    })
}

{
    const main = $("main")
    const list = new FileList($("#files"))
    const page = new DirectoryPage(main, list)
    if (!page.readOnly) initActions(main, page)
}
