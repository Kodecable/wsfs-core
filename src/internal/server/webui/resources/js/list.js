"use strict"

function fileName(row) {
    // The optional trailing slash is part of the label, not the directory name.
    const label = row.cells[0].querySelector("a").textContent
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
            header.querySelector("button").disabled = empty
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
                alert(error.message)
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
        this.#request?.abort()
        const request = this.#request = new AbortController()
        // On popstate the URL has already changed. Until the new listing arrives,
        // relative links in the old one would resolve against the wrong directory.
        if (!push) this.main.inert = true
        const toolbar = this.main.querySelector(".toolbar")
        if (toolbar) toolbar.inert = true
        try {
            const response = await fetch(url, { signal: request.signal })
            if (response.status !== 200 || response.redirected) throw new Error("Navigation failed")
            const page = new DOMParser().parseFromString(await response.text(), "text/html")
            if (request.signal.aborted) return
            const path = page.querySelector(".path")
            const body = page.querySelector("#files tbody")
            if (!path || !body || page.body.dataset.cacheid !== document.body.dataset.cacheid ||
                page.body.hasAttribute("data-readonly") !== this.readOnly)
                throw new Error("Page changed")

            if (push) history.pushState(null, "", url)
            this.directory = new URL(".", url)
            document.title = page.title
            this.main.querySelector(".path").replaceWith(path)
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
            else reject(new Error(xhr.status || I18nText("Connection failed")))
        }
        xhr.send(body)
    })
}

const webdav = {
    mkdir(url) {
        return request("MKCOL", url, null, {})
    },
    put(url, chunk, progress) {
        return request("PUT", url, chunk, { Overwrite: "T" }, progress)
    },
    patch(url, chunk, offset, progress) {
        return request("PATCH", url, chunk, {
            "Content-Type": "application/x-sabredav-partialupdate",
            "X-Update-Range": `bytes=${offset}-`,
        }, progress)
    },
}

async function uploadFile(file, url, onProgress) {
    const chunkSize = 64 * 1024 * 1024
    const maxRetries = 3
    let offset = 0
    // Empty files need one PUT. An exact multiple needs no trailing PATCH.
    do {
        const chunk = file.slice(offset, offset + chunkSize)
        const progress = loaded => onProgress(offset + loaded)
        for (let attempt = 0; ; attempt++) {
            try {
                if (offset === 0) await webdav.put(url, chunk, progress)
                else await webdav.patch(url, chunk, offset, progress)
                break
            } catch (error) {
                if (attempt === maxRetries) throw error
                progress(0)
            }
        }
        offset += chunk.size
    } while (offset < file.size)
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

async function withProgress(title, icon, action) {
    const dialog = new ProgressDialog(I18nText(title), icon)
    const closed = dialog.open()
    try {
        await action(dialog)
    } catch (error) {
        dialog.error(error.message)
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
    return withProgress("Creating", "newFolderIcon", async dialog => {
        dialog.update(name)
        try {
            await webdav.mkdir(childURL(directory, name, true))
        } catch (error) {
            dialog.error(`${I18nText("Create folder failed")} (${error.message}): ${name}`)
        }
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
    return withProgress("Uploading", "uploadFileIcon", async dialog => {
        const total = files.reduce((sum, file) => sum + file.size, 0)
        const progress = new TransferProgress()
        let completed = 0
        for (const file of files) {
            const update = loaded => {
                const value = completed + loaded
                dialog.update(file.name, total ? value / total : 0, progress.eta(value, total))
            }
            update(0)
            try {
                await uploadFile(file, childURL(directory, file.name), update)
                completed += file.size
            } catch (error) {
                dialog.error(`${I18nText("Upload failed")} (${error.message}): ${file.name}`)
            }
        }
    })
}

function initActions(main, page) {
    const toolbar = document.createElement("div")
    toolbar.className = "row toolbar"
    toolbar.innerHTML = `
        <button type="button"><span class="icon uploadFileIcon"></span><span data-t>Upload</span></button>
        <button type="button"><span class="icon newFolderIcon"></span><span data-t>New folder</span></button>`
    I18nTree(toolbar)
    toolbar.children[0].addEventListener("click", () => page.runAction(upload))
    toolbar.children[1].addEventListener("click", () => page.runAction(newFolder))
    main.querySelector(".path").after(toolbar)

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
    const main = document.querySelector("main")
    const list = new FileList(document.querySelector("#files"))
    const page = new DirectoryPage(main, list)
    if (!page.readOnly) initActions(main, page)
}
