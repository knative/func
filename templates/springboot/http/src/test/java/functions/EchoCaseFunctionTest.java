package functions;

import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.SpringBootTest.WebEnvironment;
import org.springframework.boot.webtestclient.autoconfigure.AutoConfigureWebTestClient;
import org.springframework.test.web.reactive.server.WebTestClient;

@SpringBootTest(classes = CloudFunctionApplication.class,
  webEnvironment = WebEnvironment.RANDOM_PORT)
@AutoConfigureWebTestClient
public class EchoCaseFunctionTest {

  @Autowired
  private WebTestClient client;

  @Test
  public void testReqWithBody() {
    client.post().uri("/echo")
      .bodyValue("hello")
      .exchange()
      .expectStatus().isOk()
      .expectBody(String.class).isEqualTo("OK");
  }

  @Test
  public void testReqWithoutBody() {
    client.get().uri("/echo/")
      .header("custom-header", "custom-value")
      .exchange()
      .expectStatus().isOk()
      .expectBody(String.class).isEqualTo("OK");
  }
}
