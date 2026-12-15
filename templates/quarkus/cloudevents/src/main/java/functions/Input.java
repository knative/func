package functions;

import io.quarkus.runtime.annotations.RegisterForReflection;

// Function reads it with Jackson, so register it for native builds
@RegisterForReflection
public class Input {
    private String message;

    public Input() {}

    public Input(String message) {
        this.message = message;
    }

    public String getMessage() {
        return message;
    }

    public void setMessage(String message) {
        this.message = message;
    }

    @Override
    public String toString() {
        return "Input{" +
                "message='" + message + '\'' +
                '}';
    }
}
