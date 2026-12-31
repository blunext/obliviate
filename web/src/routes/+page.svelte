<script>
    import Encrypt from "./Encrypt.svelte"
    import ShowLink from "./ShowLink.svelte"
    import Decrypt from "./Decrypt.svelte"
    import ShowMessage from "./ShowMessage.svelte"
    import {onMount} from 'svelte'

    /** @type {{data: import('./$types').PageData}} */
    let {data} = $props()
    const parts = {ENCRYPT: 0, LINK: 1, DECRYPT: 2, SHOW: 3}
    let visible = $state(parts.ENCRYPT)
    let link = $state("")
    let hash = ""
    let message = $state("")
    let messagePassword = $state("")

    function showLinkCallback(url = "") {
        // console.log("linkCallback: ", url)
        link = url
        visible = parts.LINK
    }

    function newMessageCallback() {
        // console.log("newMessageCallback: messagePassword: ", messagePassword)
        hash = ""
        visible = parts.ENCRYPT
    }

    function messageCallback(msg, msgPassword) {
        // console.log("messageCallback: msg: ", msg, "messagePassword: ", msgPassword)
        message = msg
        messagePassword = msgPassword
        visible = parts.SHOW
    }

    onMount(() => {
        // app.html keeps the English defaults when the texts could not be loaded
        if (data.lang) {
            document.documentElement.lang = data.lang
            document.title = data.title
        }
        for (const [selector, display] of [['.svelte-loading', 'none'], ['.svelte-content', 'block']]) {
            /** @type {HTMLElement} */ (document.querySelector(selector)).style.display = display
        }
        hash = window.location.hash
        if (hash) {
            visible = parts.DECRYPT
        }
    })
</script>

<h4 class="text-secondary text-center mt-2">{data.header}</h4>
<div class="container border border-primary-subtle rounded">
    <div class="mt-2 mb-2">
        {#if visible === parts.ENCRYPT}
            <Encrypt {data} {messagePassword} {showLinkCallback}/>
        {:else if visible === parts.LINK}
            <ShowLink {data} {link} {newMessageCallback}/>
        {:else if visible === parts.DECRYPT}
            <Decrypt {data} {newMessageCallback} {messageCallback}/>
        {:else if visible === parts.SHOW}
            <ShowMessage {data} {message} {newMessageCallback}/>
        {/if}
    </div>

    <div class="container mt-3">
        <div class="row">
            <div class="col-sm-1"></div>
            <div class="col">
                <hr/>
            </div>
            <div class="col-auto fw-lighter"><small>{data.infoHeader}</small></div>
            <div class="col">
                <hr/>
            </div>
            <div class="col-sm-1"></div>
        </div>
        <div class="row">
            <div class="col-sm-1"></div>
            <div class="col">
                <p class="fw-light">
                    <!-- info is HTML composed and escaped by the backend (i18n.renderInfo) -->
                    <small>{@html data.info}</small>
                </p>
            </div>
            <div class="col-sm-1"></div>
        </div>
    </div>
</div>
