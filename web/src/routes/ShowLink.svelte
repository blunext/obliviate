<script>
    import ClipboardJS from 'clipboard'
    import {onMount} from "svelte"

    /** @type {{data: import('./$types').PageData, link: string, newMessageCallback: () => void}} */
    let {data, link, newMessageCallback} = $props()
    /** @type {HTMLTextAreaElement} */
    let textarea

    onMount(() => {
        autoResize(textarea)
    })

    function autoResize(element) {
        element.style.height = '0px'
        const computed = window.getComputedStyle(element)
        const height = parseInt(computed.getPropertyValue('border-top-width'), 10)
            + parseInt(computed.getPropertyValue('border-bottom-width'), 10)
            + element.scrollHeight
        element.style.height = height + 'px'
    }

    new ClipboardJS('.btn')
</script>

<label for="link" class="text-secondary">{data.copyLink}</label>
<textarea class="form-control mb-3 bg-primary-subtle" id="link"
          value={link}
          bind:this={textarea}
          readOnly></textarea>

<div class="container">
    <div class="row">
        <div class="col-sm mb-2">
            <button type="button" class="btn btn-warning btn-lg w-100"
                    data-clipboard-action="copy"
                    data-clipboard-target="#link">{data.copyLinkButton}
            </button>
        </div>
        <div class="col-sm">
            <button type="button" class="btn btn-primary btn-lg w-100"
                    onclick={newMessageCallback}>{data.newMessageButton}
            </button>
        </div>
    </div>
</div>
