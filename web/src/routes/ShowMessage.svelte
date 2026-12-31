<script>
    /** @type {{data: import('./$types').PageData, message: string, newMessageCallback: () => void}} */
    let {data, message, newMessageCallback} = $props()
</script>

<div class="container">
    <div class="row">
        <div class="col-sm text-secondary">
            <p class="text-center">{data.decodedMessage}:</p>
            <div class="border-top my-3"></div>
            <p class="br-line">{message}</p>
        </div>
    </div>
    <div class="row">
        <div class="col-sm">
            <button type="button" class="btn btn-primary btn-lg w-100"
                    onclick={newMessageCallback}>{data.newMessageButton}
            </button>
        </div>
    </div>
</div>

<style>
    .br-line {
        white-space: pre-wrap;
    }
</style>